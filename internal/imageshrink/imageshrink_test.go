package imageshrink

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math/rand"
	"strings"
	"testing"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
)

// noisyPNG compresses badly as PNG, like a game screenshot.
func noisyPNG(t *testing.T, w, h int, alpha uint8) string {
	t.Helper()
	rng := rand.New(rand.NewSource(int64(w*h) + int64(alpha)))
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			n := uint8(rng.Intn(24))
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x) + n, G: uint8(y) + n, B: 90 + n, A: alpha})
		}
	}
	return encodePNG(t, img)
}

func encodePNG(t *testing.T, img image.Image) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func requireJPEG(t *testing.T, data string, w, h int) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatal(err)
	}
	size, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("not a JPEG: %v", err)
	}
	if size.Width != w || size.Height != h {
		t.Fatalf("size %dx%d, want %dx%d", size.Width, size.Height, w, h)
	}
}

func TestShrinkRewritesEveryRequestShape(t *testing.T) {
	data := noisyPNG(t, 320, 200, 255)
	url := pngDataURLPrefix + data
	for name, tc := range map[string]struct{ body, dataPath, mediaPath string }{
		"responses message": {
			body:     `{"input":[{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_image","image_url":"` + url + `","detail":"original"}]}]}`,
			dataPath: "input.0.content.1.image_url",
		},
		"responses tool output": {
			body:     `{"input":[{"type":"reasoning"},{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":"` + url + `"}]}]}`,
			dataPath: "input.1.output.0.image_url",
		},
		"responses computer output": {
			body:     `{"input":[{"type":"computer_call_output","output":{"type":"computer_screenshot","image_url":"` + url + `"}}]}`,
			dataPath: "input.0.output.image_url",
		},
		"chat completions": {
			body:     `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"` + url + `"}}]}]}`,
			dataPath: "messages.0.content.0.image_url.url",
		},
		"claude message": {
			body:      `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}]}]}`,
			dataPath:  "messages.0.content.0.source.data",
			mediaPath: "messages.0.content.0.source.media_type",
		},
		"claude tool result": {
			body:      `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"u","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}]}]}]}`,
			dataPath:  "messages.0.content.0.content.0.source.data",
			mediaPath: "messages.0.content.0.content.0.source.media_type",
		},
	} {
		t.Run(name, func(t *testing.T) {
			before := strings.Clone(tc.body)
			body := []byte(tc.body)
			out := Shrink(body, 1024, 90)
			if string(body) != before {
				t.Fatal("input body was modified")
			}
			if !ojson.ValidBytes(out) || len(out) >= len(body) {
				t.Fatalf("invalid or larger output: %d -> %d", len(body), len(out))
			}
			got := ojson.GetBytes(out, tc.dataPath).String()
			if tc.mediaPath == "" {
				var ok bool
				if got, ok = strings.CutPrefix(got, jpegDataURLPrefix); !ok {
					t.Fatal("data URL does not declare JPEG")
				}
			} else if media := ojson.GetBytes(out, tc.mediaPath).String(); media != "image/jpeg" {
				t.Fatalf("media type %q", media)
			}
			requireJPEG(t, got, 320, 200)

			// Everything except the image must be byte-identical.
			restored := strings.Replace(string(out), got, data, 1)
			restored = strings.Replace(restored, "image/jpeg", "image/png", 1)
			if restored != before {
				t.Fatal("bytes outside the image changed")
			}
			if again := Shrink([]byte(before), 1024, 90); !bytes.Equal(again, out) {
				t.Fatal("the same request was rewritten differently")
			}
		})
	}
}

func TestShrinkKeepsImagesItMustNotTouch(t *testing.T) {
	opaque := noisyPNG(t, 320, 200, 255)
	// A few flat colors: PNG is far smaller than JPEG here.
	flat := image.NewPaletted(image.Rect(0, 0, 1200, 1200), color.Palette{color.White, color.Black})
	for i := range flat.Pix {
		if (i/7)%3 == 0 {
			flat.Pix[i] = 1
		}
	}
	part := func(data string) string {
		return `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"` + pngDataURLPrefix + data + `"}]}]}`
	}
	for name, tc := range map[string]struct {
		body     string
		minBytes int
	}{
		"below the threshold": {part(opaque), 10 << 20},
		"transparent":         {part(noisyPNG(t, 320, 200, 128)), 1024},
		"JPEG is not smaller": {part(encodePNG(t, flat)), 1024},
		"broken base64":       {part(strings.Repeat("!", 4096)), 1024},
		"not a PNG":           {part(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), 4096))), 1024},
		"truncated PNG":       {part(opaque[:len(opaque)/2/4*4]), 1024},
		"tool call input": {
			`{"messages":[{"role":"assistant","content":[{"type":"tool_use","input":{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + opaque + `"}}}]}]}`, 1024,
		},
		"text": {
			`{"messages":[{"role":"user","content":"` + pngDataURLPrefix + opaque + `"}]}`, 1024,
		},
		"string output": {
			`{"input":[{"type":"function_call_output","output":"` + pngDataURLPrefix + opaque + `"}]}`, 1024,
		},
		"remote URL": {
			`{"input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/image/png/` + strings.Repeat("a", 4096) + `"}]}]}`, 1024,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if out := Shrink([]byte(tc.body), tc.minBytes, 90); string(out) != tc.body {
				t.Fatal("request changed")
			}
		})
	}
}

func TestShrinkRewritesOnlyEligibleImagesInOneRequest(t *testing.T) {
	large, transparent, second := noisyPNG(t, 320, 200, 255), noisyPNG(t, 320, 200, 128), noisyPNG(t, 300, 210, 255)
	var items []string
	for _, data := range []string{large, transparent, second, large} {
		items = append(items, fmt.Sprintf(`{"type":"function_call_output","output":[{"type":"input_image","image_url":"%s%s"}]}`, pngDataURLPrefix, data))
	}
	out := Shrink([]byte(`{"input":[`+strings.Join(items, ",")+`]}`), 1024, 90)
	url := func(i int) string { return ojson.GetBytes(out, fmt.Sprintf("input.%d.output.0.image_url", i)).String() }
	requireJPEG(t, strings.TrimPrefix(url(0), jpegDataURLPrefix), 320, 200)
	if url(1) != pngDataURLPrefix+transparent {
		t.Fatal("transparent image changed")
	}
	requireJPEG(t, strings.TrimPrefix(url(2), jpegDataURLPrefix), 300, 210)
	if url(3) != url(0) {
		t.Fatal("the same image was encoded differently")
	}
}
