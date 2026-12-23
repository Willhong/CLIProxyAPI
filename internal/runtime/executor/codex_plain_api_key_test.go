package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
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

// The model catalog forces the Codex identity onto some models (gpt-5.6-luna).
func TestPlainAPIKeyRequestIgnoresModelIdentityOverride(t *testing.T) {
	const model = "gpt-5.6-luna"
	if len(registry.ModelOverrideHeaders(model)) == 0 {
		t.Skip("catalog no longer overrides headers for " + model)
	}
	for _, plain := range []bool{true, false} {
		var got http.Header
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.WriteHeader(http.StatusBadRequest)
		}))
		auth := &cliproxyauth.Auth{ID: "key", Provider: "codex", Attributes: map[string]string{
			cliproxyauth.AttributeAuthKind: cliproxyauth.AuthKindAPIKey, "api_key": "synthetic", "base_url": server.URL,
			cliproxyauth.AttributeCodexDisableCloaking: strconv.FormatBool(plain),
		}}
		req := cliproxyexecutor.Request{Model: model, Payload: []byte(`{"model":"gpt-5.6-luna","input":"hi"}`)}
		opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Headers: http.Header{"User-Agent": {"OpenAI/Python 2.54.0"}}}
		_, _ = NewCodexExecutor(&config.Config{}).ExecuteStream(context.Background(), auth, req, opts)
		server.Close()
		if got == nil {
			t.Fatal("request did not reach the upstream")
		}
		claims := got.Get("Originator") != "" || strings.Contains(got.Get("User-Agent"), "codex")
		if claims == plain {
			t.Fatalf("plain=%v: User-Agent %q Originator %q", plain, got.Get("User-Agent"), got.Get("Originator"))
		}
	}
}
