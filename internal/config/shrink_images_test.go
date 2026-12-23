package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestShrinkImagesConfigLoadsFromRequests(t *testing.T) {
	load := func(body string) ShrinkImagesConfig {
		t.Helper()
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("config-version: 8\n"+body), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.ShrinkImages
	}

	if got := load(""); got.Enabled || got.EffectiveMinBytes() != 262144 || got.EffectiveJPEGQuality() != 90 {
		t.Fatalf("defaults: %+v", got)
	}
	got := load("requests:\n  shrink-images:\n    enabled: true\n    min-bytes: 1000\n    jpeg-quality: 80\n")
	if !got.Enabled || got.EffectiveMinBytes() != 1000 || got.EffectiveJPEGQuality() != 80 {
		t.Fatalf("configured: %+v", got)
	}
}
