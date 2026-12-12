package openai

import (
	"sort"
	"strings"
)

// sortModelCatalog keeps each owner together and orders the groups by their
// newest catalog timestamp. Missing owners and timestamps sort last.
func sortModelCatalog(models []map[string]any) {
	newest := make(map[string]int64)
	for _, model := range models {
		owner, created := catalogOwner(model), catalogCreated(model)
		if created > newest[owner] {
			newest[owner] = created
		}
	}
	sort.SliceStable(models, func(i, j int) bool {
		left, right := models[i], models[j]
		a, b := catalogOwner(left), catalogOwner(right)
		if a != b {
			if a == "" || b == "" {
				return b == ""
			}
			if newest[a] != newest[b] {
				return newest[a] > newest[b]
			}
			return a < b
		}
		if ca, cb := catalogCreated(left), catalogCreated(right); ca != cb {
			return ca > cb
		}
		return catalogString(left, "id") < catalogString(right, "id")
	})
}

func catalogOwner(model map[string]any) string {
	return strings.ToLower(catalogString(model, "owned_by"))
}

func catalogString(model map[string]any, key string) string {
	value, _ := model[key].(string)
	return strings.TrimSpace(value)
}

func catalogCreated(model map[string]any) int64 {
	value, _ := model["created"].(int64) // ModelRegistry publishes ModelInfo.Created as int64.
	return max(value, 0)
}
