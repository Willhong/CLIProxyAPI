// Package imageshrink re-encodes large inline PNG images as JPEG before a request
// is sent upstream.
//
// Agent clients resend every screenshot of a conversation as the original PNG on
// each turn. The total can exceed the upstream request size limit long before the
// conversation reaches its token limit, so token-based compaction never runs.
package imageshrink

import (
	"bytes"
	"crypto/sha256"
	"image/jpeg"
	"image/png"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/cache"
	log "github.com/sirupsen/logrus"
)

const (
	pngDataURLPrefix  = "data:image/png;base64,"
	jpegDataURLPrefix = "data:image/jpeg;base64,"

	// maxPixels bounds the memory used to decode one image.
	maxPixels = 50_000_000
	// maxNesting covers a tool result that holds content parts.
	maxNesting = 3
	// cacheEntries bounds the remembered results. Every turn resends the earlier
	// images, so without a cache each turn would encode all of them again.
	cacheEntries = 512
)

type cacheKey struct {
	sum     [sha256.Size]byte
	quality int
}

// results maps a PNG to its base64 JPEG, or to "" when the PNG must be kept.
var results = cache.NewBoundedLRU[cacheKey, string](cacheEntries, nil)

// target is one inline PNG and the JSON paths that change when it is replaced.
type target struct {
	data      string
	dataPath  string
	mediaPath string // set only for Claude sources, which carry the type separately
}

// Shrink returns body with every inline PNG of at least minBytes re-encoded as a
// JPEG of the same dimensions. The decision depends on each image alone, so an
// image is always rewritten to the same bytes and upstream prompt caches keep
// matching. Images with transparency, images that do not get smaller, and
// anything that fails to decode are left unchanged. It returns body itself when
// nothing changes and never modifies it in place.
func Shrink(body []byte, minBytes, quality int) []byte {
	if len(body) < minBytes || !bytes.Contains(body, []byte("image/png")) {
		return body
	}
	targets := findTargets(body, base64.StdEncoding.EncodedLen(minBytes))
	if len(targets) == 0 {
		return body
	}

	encoded := make([]string, len(targets))
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))
	for i := range targets {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() {
				<-slots
				wg.Done()
			}()
			encoded[i] = toJPEG(targets[i].data, quality)
		}()
	}
	wg.Wait()

	doc := ojson.NewDoc(body)
	changed, before, after := 0, 0, 0
	for i, t := range targets {
		if encoded[i] == "" {
			continue
		}
		value := encoded[i]
		if t.mediaPath == "" {
			value = jpegDataURLPrefix + value
		} else if err := doc.Set(t.mediaPath, "image/jpeg"); err != nil {
			log.Warnf("image shrink: set media type: %v", err)
			return body
		}
		if err := doc.Set(t.dataPath, value); err != nil {
			log.Warnf("image shrink: set image data: %v", err)
			return body
		}
		changed++
		before += len(t.data)
		after += len(encoded[i])
	}
	if changed == 0 {
		return body
	}
	log.Debugf("image shrink: re-encoded %d images, %d -> %d base64 bytes", changed, before, after)
	return doc.Bytes()
}

// findTargets visits only message content and tool outputs. Tool call arguments
// can hold look-alike objects and must reach the upstream untouched.
func findTargets(body []byte, minEncoded int) []target {
	var targets []target
	for _, list := range []string{"input", "messages"} {
		items := ojson.GetBytesNoCopy(body, list)
		if !items.IsArray() {
			continue
		}
		index := 0
		items.ForEach(func(_, item ojson.Result) bool {
			path := list + "." + strconv.Itoa(index)
			index++
			for _, field := range []string{"content", "output"} {
				targets = appendParts(targets, item.Get(field), path+"."+field, minEncoded, 0)
			}
			return true
		})
	}
	return targets
}

func appendParts(targets []target, value ojson.Result, path string, minEncoded, depth int) []target {
	if depth >= maxNesting {
		return targets
	}
	if value.IsObject() {
		return appendPart(targets, value, path, minEncoded, depth)
	}
	if !value.IsArray() {
		return targets
	}
	index := 0
	value.ForEach(func(_, part ojson.Result) bool {
		targets = appendPart(targets, part, path+"."+strconv.Itoa(index), minEncoded, depth)
		index++
		return true
	})
	return targets
}

func appendPart(targets []target, part ojson.Result, path string, minEncoded, depth int) []target {
	switch part.Get("type").String() {
	case "input_image", "computer_screenshot":
		return appendDataURL(targets, part.Get("image_url"), path+".image_url", minEncoded)
	case "image_url":
		return appendDataURL(targets, part.Get("image_url.url"), path+".image_url.url", minEncoded)
	case "image":
		source := part.Get("source")
		data := source.Get("data")
		if source.Get("type").String() != "base64" || source.Get("media_type").String() != "image/png" ||
			data.Type != ojson.String || len(data.Raw) < minEncoded {
			return targets
		}
		return append(targets, target{data: data.String(), dataPath: path + ".source.data", mediaPath: path + ".source.media_type"})
	case "tool_result":
		return appendParts(targets, part.Get("content"), path+".content", minEncoded, depth+1)
	}
	return targets
}

func appendDataURL(targets []target, url ojson.Result, path string, minEncoded int) []target {
	if url.Type != ojson.String || len(url.Raw) < minEncoded {
		return targets
	}
	data, ok := strings.CutPrefix(url.String(), pngDataURLPrefix)
	if !ok {
		return targets
	}
	return append(targets, target{data: data, dataPath: path})
}

func toJPEG(data string, quality int) string {
	key := cacheKey{sum: sha256.Sum256([]byte(data)), quality: quality}
	if result, ok := results.Get(key); ok {
		return result
	}
	result := encodeJPEG(data, quality)
	return results.GetOrAdd(key, func() string { return result })
}

func encodeJPEG(data string, quality int) string {
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return ""
	}
	size, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || size.Width <= 0 || size.Height <= 0 || size.Width > maxPixels/size.Height {
		return ""
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	// JPEG has no alpha channel; dropping it would change what the model sees.
	if o, ok := img.(interface{ Opaque() bool }); !ok || !o.Opaque() {
		return ""
	}
	var out bytes.Buffer
	if err = jpeg.Encode(&out, img, &jpeg.Options{Quality: quality}); err != nil || out.Len() >= len(raw) {
		return ""
	}
	return base64.StdEncoding.EncodeToString(out.Bytes())
}
