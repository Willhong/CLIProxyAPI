package cliproxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	claudemodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/claude/models"
	codexmodels "github.com/router-for-me/CLIProxyAPI/v8/internal/client/codex/models"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/modelcatalog"
)

func TestLiteLLMDiscovery(t *testing.T) {
	var response atomic.Value
	response.Store(`{"data":[{"model_name":"test-local","model_info":{"max_input_tokens":131072,"max_output_tokens":8192,"supports_vision":true,"supports_reasoning":true,"reasoning_effort_levels":["low","high"]}},{"model_name":"test-local"},{"model_name":"embed","model_info":{"mode":"embedding"}}]}`)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/model/info" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("unexpected catalog path or credential")
			w.WriteHeader(401)
			return
		}
		if response.Load() == "redirect" {
			http.Redirect(w, r, "/elsewhere", 302)
			return
		}
		_, _ = fmt.Fprint(w, response.Load())
	}))
	defer gateway.Close()
	cfg := &config.Config{OpenAICompatibility: []config.OpenAICompatibility{{
		Name: "LLM Console", Prefix: "console", LiteLLMDiscovery: true, BaseURL: gateway.URL + "/v1",
		APIKeyEntries: []config.OpenAICompatibilityAPIKey{{APIKey: "fixture"}},
	}}}
	mgr := coreauth.NewManager(nil, nil, nil)
	mgr.SetConfig(cfg)
	s := &Service{cfg: cfg, coreManager: mgr}
	ctx := t.Context()
	s.registerConfigAPIKeyAuths(ctx, cfg)
	auths := mgr.List()
	if len(auths) != 1 {
		t.Fatalf("got %d credentials", len(auths))
	}
	a := auths[0]
	reg := registry.GetGlobalRegistry()
	t.Cleanup(func() { reg.UnregisterClient(a.ID) })
	reg.RegisterClient(t.Name(), "other", []*ModelInfo{{ID: "test-local", OwnedBy: "other"}})
	t.Cleanup(func() { reg.UnregisterClient(t.Name()) })
	s.refreshLiteLLMModels(ctx)
	const route = "console/test-local"
	models, epoch := reg.GetModelsAndEpochForClient(a.ID)
	if len(models) != 1 || models[0].ID != route || models[0].ContextLength != 131072 || models[0].MaxCompletionTokens != 8192 || !slices.Equal(models[0].SupportedInputModalities, []string{"text", "image"}) || models[0].Thinking == nil || !slices.Equal(models[0].Thinking.Levels, []string{"low", "high"}) {
		t.Fatalf("bad discovery: %+v", models)
	}
	if mgr.ResolveExecutionModel(a, route) != "test-local" || reg.ClientSupportsModel(a.ID, "test-local") {
		t.Fatal("prefix routing failed")
	}
	claude := claudemodels.BuildResponse(reg.GetAvailableModels("claude"), false)["data"].([]map[string]any)
	if !slices.ContainsFunc(claude, func(m map[string]any) bool {
		return modelcatalog.ResolveClaudeModelID(m["id"].(string)) == route && m["display_name"] == "LLM Console · test-local"
	}) {
		t.Fatal("missing Claude Code route")
	}
	codex := codexmodels.BuildResponseForClient(reg.GetAvailableModels("openai"), reg.GetModelProviders, false, "0.180.0")["models"].([]map[string]any)
	if !slices.ContainsFunc(codex, func(m map[string]any) bool {
		return m["slug"] == route && m["visibility"] == "list" && m["context_window"] == 131072
	}) {
		t.Fatal("missing Codex route")
	}
	s.registerModelsForAuthWithCache(ctx, a, s.newOpenAICompatibilityRegistrationCache())
	s.refreshLiteLLMModels(ctx)
	for _, invalid := range []string{`{}`, `{"data":null}`, `{"data":[{}]}`, `not json`, "redirect"} {
		response.Store(invalid)
		s.refreshLiteLLMModels(ctx)
		if reg.ClientRegistrationEpoch(a.ID) != epoch || !reg.ClientSupportsModel(a.ID, route) {
			t.Fatalf("replaced last valid list on %s", invalid)
		}
	}
	response.Store(`{"data":[{"model_name":"replacement"}]}`)
	s.refreshLiteLLMModels(ctx)
	if reg.ClientSupportsModel(a.ID, route) || !reg.ClientSupportsModel(a.ID, "console/replacement") {
		t.Fatal("model switch not reflected")
	}
	response.Store(`{"data":[]}`)
	s.refreshLiteLLMModels(ctx)
	if len(reg.GetModelsForClient(a.ID)) != 0 || !reg.ClientSupportsModel(t.Name(), "test-local") {
		t.Fatal("empty list should only clear this key")
	}
}
