package executor

import (
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestPlainAPIKeyRequestDoesNotClaimCodex(t *testing.T) {
	auth := &cliproxyauth.Auth{Provider: "codex", Attributes: map[string]string{
		"api_key": "synthetic", cliproxyauth.AttributeCodexDisableCloaking: "true",
	}}
	for _, agent := range []string{"OpenAI/Python 2.54.0", ""} {
		req, _ := http.NewRequest(http.MethodPost, "https://api.openai.com/v1/responses", nil)
		client := http.Header{}
		if agent != "" {
			client.Set("User-Agent", agent)
		}
		applyCodexHeadersFromSources(req, auth, "synthetic", false, &config.Config{}, client)
		if got := req.Header.Get("User-Agent"); got != agent {
			t.Fatalf("User-Agent = %q, want %q", got, agent)
		}
		for name := range req.Header {
			if lower := strings.ToLower(name); lower == "originator" || strings.HasPrefix(lower, "x-codex-") {
				t.Fatalf("plain API request carries %s", name)
			}
		}
	}
}
