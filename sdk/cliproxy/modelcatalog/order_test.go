package modelcatalog_test

import (
	"slices"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/modelcatalog"
)

func TestSortForClient(t *testing.T) {
	models := []map[string]any{
		{"id": "llmconsole/alpha", "owned_by": "LLM Console"},
		{"id": "llmconsole/zeta", "created": int64(10)},
		{"id": "claude-old", "created_at": "2026-01-01T00:00:00Z"},
		{"id": "sonnet", "owned_by": "Anthropic", "created_at": "2026-02-01T00:00:00Z"},
		{"id": "gpt-old", "created": int64(99)},
		{"id": "sol", "owned_by": "OpenAI", "created": int64(100)},
	}
	for _, tc := range []struct {
		client        string
		first, second string
	}{
		{"pi", "llmconsole/zeta", "llmconsole/alpha"},
		{"claude", "sonnet", "claude-old"},
		{"codex", "sol", "gpt-old"},
	} {
		t.Run(tc.client, func(t *testing.T) {
			rows := slices.Clone(models)
			modelcatalog.SortForClient(rows, tc.client)
			if rows[0]["id"] != tc.first || rows[1]["id"] != tc.second {
				t.Fatalf("first two models = %v, want %s and %s", rows[:2], tc.first, tc.second)
			}
		})
	}
}
