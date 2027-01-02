package modelcatalog

import (
	"sort"
	"strings"
	"time"
)

// SortForClient orders a private catalog slice before IDs are rewritten for the wire.
// Generic lists group owners by recency. Claude retains display order outside its
// preferred group, while Codex retains the generic order outside its own group.
func SortForClient(models []map[string]any, client string) {
	newest := make(map[string]int64)
	for _, model := range models {
		owner, created := catalogOwner(model), catalogCreated(model)
		if created > newest[owner] {
			newest[owner] = created
		}
	}
	sort.SliceStable(models, func(i, j int) bool {
		left, right := models[i], models[j]
		a, b := preferred(left, client), preferred(right, client)
		if a != b {
			return a
		}
		if !a && client != "claude" {
			x, y := catalogOwner(left), catalogOwner(right)
			if x != y {
				if x == "" || y == "" {
					return y == ""
				}
				if newest[x] != newest[y] {
					return newest[x] > newest[y]
				}
				return x < y
			}
		}
		if a || client != "claude" {
			if x, y := catalogCreated(left), catalogCreated(right); x != y {
				return x > y
			}
		}
		if client == "claude" {
			if x, y := catalogString(left, "display_name"), catalogString(right, "display_name"); x != y {
				return x < y
			}
		}
		return catalogString(left, "id") < catalogString(right, "id")
	})
}

func preferred(model map[string]any, client string) bool {
	owner := catalogOwner(model)
	id := strings.ToLower(catalogString(model, "id"))
	switch client {
	case "claude":
		return owner == "anthropic" || owner == "claude" || strings.HasPrefix(id, "claude-")
	case "codex":
		return owner == "openai" || owner == "codex" || strings.HasPrefix(id, "gpt-") || strings.HasPrefix(id, "codex-")
	case "pi":
		return owner == "llm console" || strings.HasPrefix(id, "llmconsole/")
	}
	return false
}

func catalogOwner(model map[string]any) string {
	return strings.ToLower(catalogString(model, "owned_by"))
}

func catalogString(model map[string]any, key string) string {
	value, _ := model[key].(string)
	return strings.TrimSpace(value)
}

func catalogCreated(model map[string]any) int64 {
	if created, ok := model["created"].(int64); ok {
		return max(created, 0)
	}
	if raw := catalogString(model, "created_at"); raw != "" {
		if created, err := time.Parse(time.RFC3339, raw); err == nil {
			return max(created.Unix(), 0)
		}
	}
	return 0
}
