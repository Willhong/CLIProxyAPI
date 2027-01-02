// Package models builds model catalogs for Anthropic clients.
package models

import "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/modelcatalog"

// BuildResponse builds an Anthropic model response from available models.
func BuildResponse(availableModels []map[string]any, disableCloaking bool) map[string]any {
	models := make([]map[string]any, len(availableModels))
	for i, model := range availableModels {
		models[i] = cloneModel(model)
	}
	modelcatalog.SortForClient(models, "claude")
	if !disableCloaking {
		for _, model := range models {
			if id, ok := model["id"].(string); ok {
				model["id"] = modelcatalog.ClaudeModelID(id)
			}
		}
	}

	firstID := ""
	lastID := ""
	if len(models) > 0 {
		firstID, _ = models[0]["id"].(string)
		lastID, _ = models[len(models)-1]["id"].(string)
	}

	return map[string]any{
		"data":     models,
		"has_more": false,
		"first_id": firstID,
		"last_id":  lastID,
	}
}

func cloneModel(model map[string]any) map[string]any {
	cloned := make(map[string]any, len(model))
	for key, value := range model {
		cloned[key] = value
	}
	return cloned
}
