package auth

import (
	"net/http"
	"path/filepath"
	"testing"
)

func TestSubscriptionFallbackExcludesCodexClients(t *testing.T) {
	clients := []struct {
		name    string
		headers map[string]string
		codex   bool
	}{
		{"codex exec", map[string]string{"Originator": "codex_exec", "User-Agent": "codex_exec/0.180.0"}, true},
		{"codex inside bb", map[string]string{"Originator": "bb", "User-Agent": "bb/0.180.0"}, true},
		{"codex window header only", map[string]string{"X-Codex-Window-Id": "w:0"}, true},
		{"codex user agent only", map[string]string{"User-Agent": "Codex Desktop/1.0"}, true},
		{"hermes", map[string]string{"User-Agent": "OpenAI/Python 2.54.0", "X-Stainless-Lang": "python"}, false},
		{"no agent", nil, false},
	}
	for _, exclude := range []bool{true, false} {
		for _, client := range clients {
			t.Run(client.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "bindings.db")
				if err := InitializeConversationBindings(path); err != nil {
					t.Fatal(err)
				}
				m, ctx, opts := fallbackManager(t, "codex", path)
				if exclude {
					paid, _ := m.GetByID("paid")
					paid.Attributes["subscription_fallback_exclude_codex_clients"] = "true"
					if _, err := m.Update(ctx, paid); err != nil {
						t.Fatal(err)
					}
				}
				exhaustFallback(t, m, "subscription")
				headers := http.Header{}
				for k, v := range opts.Headers {
					headers[k] = v
				}
				for k, v := range client.headers {
					headers.Set(k, v)
				}
				opts.Headers = headers
				a, _, err := m.pickNext(ctx, "codex", "fallback-model", opts, nil)
				if exclude && client.codex {
					// The client keeps seeing the subscription cooldown, never the key.
					if err == nil && a.ID == "paid" {
						t.Fatal("codex client reached the API key")
					}
					return
				}
				if err != nil || a.ID != "paid" {
					t.Fatalf("want paid key, got %v %v", a, err)
				}
			})
		}
	}
}
