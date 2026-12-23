package auth

import (
	"unsafe"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/imageshrink"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// shrinkRequestImages re-encodes large inline PNG images when the config enables
// it. It runs once per request, before credential selection, so every provider and
// every retry sees the same body. Image generation and edit requests keep their
// source images.
func (m *Manager) shrinkRequestImages(req cliproxyexecutor.Request, opts cliproxyexecutor.Options) (cliproxyexecutor.Request, cliproxyexecutor.Options) {
	cfg, _ := m.runtimeConfig.Load().(*internalconfig.Config)
	if cfg == nil || !cfg.ShrinkImages.Enabled || isOpenAIImageExecutionOptions(opts) {
		return req, opts
	}
	minBytes, quality := cfg.ShrinkImages.EffectiveMinBytes(), cfg.ShrinkImages.EffectiveJPEGQuality()
	// Handlers normally pass one buffer as both the payload and the original request.
	shared := len(req.Payload) == len(opts.OriginalRequest) && unsafe.SliceData(req.Payload) == unsafe.SliceData(opts.OriginalRequest)
	req.Payload = imageshrink.Shrink(req.Payload, minBytes, quality)
	if shared {
		opts.OriginalRequest = req.Payload
	} else {
		opts.OriginalRequest = imageshrink.Shrink(opts.OriginalRequest, minBytes, quality)
	}
	return req, opts
}
