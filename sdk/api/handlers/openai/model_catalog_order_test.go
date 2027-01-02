package openai

import (
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

func TestModelCatalogOrderByClient(t *testing.T) {
	const clientID = "catalog-order-test"
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(clientID, "codex", []*registry.ModelInfo{
		{ID: "catalog-openai-old", OwnedBy: "OpenAI", Created: 10},
		{ID: "catalog-claude-new", OwnedBy: "anthropic", Created: 70},
		{ID: "llmconsole/local", OwnedBy: "LLM Console"},
		{ID: "catalog-openai-no-date", OwnedBy: "openai"},
		{ID: "catalog-unknown", Created: 99},
		{ID: "catalog-openai-new", OwnedBy: "openai", Created: 50},
		{ID: "catalog-claude-tie-z", OwnedBy: "anthropic", Created: 20},
		{ID: "catalog-claude-tie-a", OwnedBy: "anthropic", Created: 20},
		{ID: "catalog-google", OwnedBy: "google", Created: 30},
	})
	t.Cleanup(func() { reg.UnregisterClient(clientID) })

	h := NewOpenAIAPIHandler(handlers.NewBaseAPIHandlers(&config.SDKConfig{}, nil))
	claude := []string{"catalog-claude-new", "catalog-claude-tie-a", "catalog-claude-tie-z"}
	gpt := []string{"catalog-openai-new", "catalog-openai-old", "catalog-openai-no-date"}
	other := []string{"catalog-google", "llmconsole/local", "catalog-unknown"}
	for _, tc := range []struct {
		name, query, list, id string
		want                  []string
	}{
		{"openai", "", "data", "id", slices.Concat(claude, gpt, other)},
		{"codex", "?client_version=0.180.0", "models", "slug", slices.Concat(gpt, claude, other)},
		{"pi", "?client_version=pi", "models", "slug", slices.Concat([]string{"llmconsole/local"}, claude, gpt, []string{"catalog-google", "catalog-unknown"})},
		{"openai after clients", "", "data", "id", slices.Concat(claude, gpt, other)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/v1/models"+tc.query, nil)
			h.OpenAIModels(c)
			if w.Code != 200 {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
			}
			rows := ojson.GetBytes(w.Body.Bytes(), tc.list).Array()
			got := make([]string, 0, len(rows))
			for i, row := range rows {
				got = append(got, row.Get(tc.id).String())
				if priority := row.Get("priority").Int(); tc.list == "models" && priority != int64(i+1) {
					t.Fatalf("priority at %d: %d", i, priority)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("order = %v, want %v", got, tc.want)
			}
		})
	}
}
