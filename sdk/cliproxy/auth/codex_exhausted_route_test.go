package auth

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func exhaustedRouteManager(t *testing.T, routes map[string]string) *Manager {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bindings.db")
	if err := InitializeConversationBindings(path); err != nil {
		t.Fatal(err)
	}
	m, ctx, _ := fallbackManager(t, "codex", path)
	paid, _ := m.GetByID("paid")
	paid.Attributes["subscription_fallback_exclude_codex_clients"] = "true"
	if _, err := m.Update(ctx, paid); err != nil {
		t.Fatal(err)
	}
	m.executors["claude"] = schedulerTestExecutor{}
	for _, a := range []*Auth{
		{ID: "claude-subscription", Provider: "claude", Attributes: map[string]string{AttributeAuthKind: AuthKindOAuth}},
		{ID: "claude-paid", Provider: "claude", Attributes: map[string]string{AttributeAuthKind: AuthKindAPIKey, "subscription_fallback_auth_id": "claude-subscription", "subscription_fallback_enabled": "true"}},
	} {
		registry.GetGlobalRegistry().RegisterClient(a.ID, "claude", []*registry.ModelInfo{{ID: "claude-target"}})
		t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(a.ID) })
		if _, err := m.Register(context.Background(), a); err != nil {
			t.Fatal(err)
		}
	}
	m.runtimeConfig.Store(&internalconfig.Config{Routing: internalconfig.RoutingConfig{StrictConversationAffinity: true, ConversationBindingsFile: path, CodexExhaustedModels: routes}})
	return m
}

func codexHeaders() http.Header {
	return http.Header{"Originator": {"bb"}, ConversationIDHeader: {"synthetic-thread"}}
}

func TestCodexExhaustedRouteOnlyWhenTheLimitIsReached(t *testing.T) {
	all := map[string]string{"*": "claude-target"}
	limited := func(t *testing.T, m *Manager) { exhaustFallback(t, m, "subscription") }
	for name, tc := range map[string]struct {
		routes  map[string]string
		headers http.Header
		prepare func(*testing.T, *Manager)
		want    string
	}{
		"limit reached":       {all, codexHeaders(), limited, "claude-target"},
		"exact entry wins":    {map[string]string{"*": "other", "fallback-model": "claude-target"}, codexHeaders(), limited, "claude-target"},
		"entry opted out":     {map[string]string{"*": "claude-target", "fallback-model": ""}, codexHeaders(), limited, ""},
		"not configured":      {nil, codexHeaders(), limited, ""},
		"unknown target":      {map[string]string{"*": "missing"}, codexHeaders(), limited, ""},
		"limit not reached":   {all, codexHeaders(), func(*testing.T, *Manager) {}, ""},
		"another application": {all, http.Header{"User-Agent": {"OpenAI/Python 2.54.0"}}, limited, ""},
		"transient rate limit": {all, codexHeaders(), func(t *testing.T, m *Manager) {
			retry := time.Hour
			m.MarkResult(context.Background(), Result{AuthID: "subscription", Provider: "codex", Model: "fallback-model", Error: &Error{HTTPStatus: 429, Message: `{"error":{"type":"rate_limit_error"}}`}, RetryAfter: &retry, CredentialScope: true})
		}, ""},
		"another subscription is free": {all, codexHeaders(), func(t *testing.T, m *Manager) {
			registry.GetGlobalRegistry().RegisterClient("second", "codex", []*registry.ModelInfo{{ID: "fallback-model"}})
			t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient("second") })
			if _, err := m.Register(context.Background(), &Auth{ID: "second", Provider: "codex", Attributes: map[string]string{AttributeAuthKind: AuthKindOAuth}}); err != nil {
				t.Fatal(err)
			}
			limited(t, m)
		}, ""},
		"only the paid target is free": {all, codexHeaders(), func(t *testing.T, m *Manager) {
			limited(t, m)
			claude, _ := m.GetByID("claude-subscription")
			claude.Disabled = true
			if _, err := m.Update(context.Background(), claude); err != nil {
				t.Fatal(err)
			}
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := exhaustedRouteManager(t, tc.routes)
			tc.prepare(t, m)
			provider, target := m.CodexExhaustedRoute(tc.headers, "fallback-model")
			if target != tc.want || (provider == "claude") != (tc.want != "") {
				t.Fatalf("route = %q %q, want model %q", provider, target, tc.want)
			}
		})
	}
}

// The same conversation uses Claude while Codex is limited and its own Codex account
// afterwards, and the substitute never reaches the paid Claude key.
func TestCodexExhaustedRouteKeepsBindingsAndAvoidsPaidKeys(t *testing.T) {
	m := exhaustedRouteManager(t, map[string]string{"*": "claude-target"})
	ctx := WithConversationCaller(context.Background(), "synthetic-caller")
	pick := func(provider, model string, metadata map[string]any) (string, error) {
		a, _, err := m.pickNext(ctx, provider, model, cliproxyexecutor.Options{Headers: codexHeaders(), Metadata: metadata}, nil)
		if err != nil {
			return "", err
		}
		return a.ID, nil
	}
	if id, err := pick("codex", "fallback-model", nil); err != nil || id != "subscription" {
		t.Fatalf("codex turn picked %q %v", id, err)
	}
	only := map[string]any{SubscriptionsOnlyMetadataKey: true}
	if id, err := pick("claude", "claude-target", only); err != nil || id != "claude-subscription" {
		t.Fatalf("substitute turn picked %q %v", id, err)
	}
	if id, err := pick("codex", "fallback-model", nil); err != nil || id != "subscription" {
		t.Fatalf("turn after the reset picked %q %v", id, err)
	}
	retry := time.Hour
	resultCtx := logging.WithFreshResponseHeadersHolder(context.Background())
	logging.SetResponseHeaders(resultCtx, http.Header{"Anthropic-Ratelimit-Unified-7d-Status": {"rejected"}})
	m.MarkResult(resultCtx, Result{AuthID: "claude-subscription", Provider: "claude", Model: "claude-target", Error: &Error{HTTPStatus: 429, Message: "limit"}, RetryAfter: &retry, CredentialScope: true})
	if id, err := pick("claude", "claude-target", nil); err != nil || id != "claude-paid" {
		t.Fatalf("a client that chose Claude picked %q %v, want its linked key", id, err)
	}
	if id, err := pick("claude", "claude-target", only); err == nil {
		t.Fatalf("substitute turn reached %q after the Claude limit", id)
	}
}
