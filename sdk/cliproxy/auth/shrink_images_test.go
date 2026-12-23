package auth

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"math/rand"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/base64"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type bodyCaptureExecutor struct {
	payload, original []byte
}

func (e *bodyCaptureExecutor) capture(req cliproxyexecutor.Request, opts cliproxyexecutor.Options) {
	e.payload, e.original = req.Payload, opts.OriginalRequest
}

func (e *bodyCaptureExecutor) Identifier() string { return "claude" }

func (e *bodyCaptureExecutor) Execute(_ context.Context, _ *Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	e.capture(req, opts)
	return cliproxyexecutor.Response{Payload: []byte(`{}`)}, nil
}

func (e *bodyCaptureExecutor) ExecuteStream(_ context.Context, _ *Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
	e.capture(req, opts)
	chunks := make(chan cliproxyexecutor.StreamChunk, 1)
	chunks <- cliproxyexecutor.StreamChunk{Payload: []byte("data: {}\n\n")}
	close(chunks)
	return &cliproxyexecutor.StreamResult{Chunks: chunks}, nil
}

func (e *bodyCaptureExecutor) CountTokens(_ context.Context, _ *Auth, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	e.capture(req, opts)
	return cliproxyexecutor.Response{Payload: []byte(`{}`)}, nil
}

func (e *bodyCaptureExecutor) Refresh(_ context.Context, auth *Auth) (*Auth, error) { return auth, nil }

func (e *bodyCaptureExecutor) HttpRequest(context.Context, *Auth, *http.Request) (*http.Response, error) {
	return nil, nil
}

func TestManagerShrinksImagesOnEveryExecutionPath(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 400, 300))
	rng := rand.New(rand.NewSource(1))
	for i := range img.Pix {
		img.Pix[i] = uint8(rng.Intn(40)) + 100
		if i%4 == 3 {
			img.Pix[i] = 255
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"input":[{"type":"function_call_output","output":[{"type":"input_image","image_url":"data:image/png;base64,` +
		base64.StdEncoding.EncodeToString(buf.Bytes()) + `"}]}]}`)

	run := map[string]func(*Manager, cliproxyexecutor.Request, cliproxyexecutor.Options) error{
		"execute": func(m *Manager, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) error {
			_, err := m.Execute(context.Background(), []string{"claude"}, req, opts)
			return err
		},
		"stream": func(m *Manager, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) error {
			result, err := m.ExecuteStream(context.Background(), []string{"claude"}, req, opts)
			if err == nil {
				for range result.Chunks {
				}
			}
			return err
		},
		"count": func(m *Manager, req cliproxyexecutor.Request, opts cliproxyexecutor.Options) error {
			_, err := m.ExecuteCount(context.Background(), []string{"claude"}, req, opts)
			return err
		},
	}
	for name, execute := range run {
		for _, tc := range []struct {
			label   string
			enabled bool
			format  sdktranslator.Format
			shrunk  bool
		}{
			{"enabled", true, sdktranslator.FormatOpenAIResponse, true},
			{"disabled", false, sdktranslator.FormatOpenAIResponse, false},
			{"image endpoint", true, sdktranslator.FromString("openai-image"), false},
		} {
			t.Run(name+"/"+tc.label, func(t *testing.T) {
				executor := &bodyCaptureExecutor{}
				m := NewManager(nil, &RoundRobinSelector{}, nil)
				m.executors["claude"] = executor
				if _, err := m.Register(context.Background(), &Auth{ID: "c1", Provider: "claude"}); err != nil {
					t.Fatal(err)
				}
				cfg := &internalconfig.Config{}
				cfg.ShrinkImages = internalconfig.ShrinkImagesConfig{Enabled: tc.enabled, MinBytes: 1024}
				m.runtimeConfig.Store(cfg)
				req := cliproxyexecutor.Request{Payload: body}
				if err := execute(m, req, cliproxyexecutor.Options{OriginalRequest: body, SourceFormat: tc.format}); err != nil {
					t.Fatal(err)
				}
				for label, got := range map[string][]byte{"payload": executor.payload, "original request": executor.original} {
					if shrunk := bytes.Contains(got, []byte("data:image/jpeg;base64,")) && len(got) < len(body); shrunk != tc.shrunk {
						t.Errorf("%s: shrunk = %t, want %t (%d -> %d bytes)", label, shrunk, tc.shrunk, len(body), len(got))
					}
				}
			})
		}
	}
}
