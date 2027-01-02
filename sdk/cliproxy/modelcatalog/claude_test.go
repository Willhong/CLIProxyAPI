package modelcatalog_test

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/modelcatalog"
)

func TestClaudeModelID(t *testing.T) {
	tests := []struct {
		name string
		id   string
		want string
	}{
		{"empty", "", ""},
		{"already has claude prefix", "claude-sonnet-4-6", "claude-sonnet-4-6"},
		{"contains claude mid-string is reversed", "my-claude-custom", "claude-external-dd-motsuc-edualc-ym"},
		{"uppercase Claude prefix is reversed", "Claude-Opus-4", "claude-external-dd-4-supO-edualC"},
		{"gpt model is reversed", "gpt-4o", "claude-external-dd-o4-tpg"},
		{"gemini model is reversed", "gemini-2.5-pro", "claude-external-dd-orp-5.2-inimeg"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := modelcatalog.ClaudeModelID(tt.id); got != tt.want {
				t.Fatalf("modelcatalog.ClaudeModelID(%q) = %q, want %q", tt.id, got, tt.want)
			}
		})
	}
}

func TestResolveClaudeModelID(t *testing.T) {
	tests := []struct {
		name string
		id   string
		want string
	}{
		{"empty", "", ""},
		{"plain claude id unchanged", "claude-sonnet-4-6", "claude-sonnet-4-6"},
		{"non encoded id unchanged", "gpt-4o", "gpt-4o"},
		{"current external model", "claude-external-dd-o4-tpg", "gpt-4o"},
		{"current local model with thinking", "claude-external-dd-lacol/elosnocmll(high)", "llmconsole/local(high)"},
		{"legacy local model with thinking", "claude-fable-5-dd-lacol/elosnocmll(high)", "llmconsole/local(high)"},
		{"empty current alias unchanged", "claude-external-dd-(high)", "claude-external-dd-(high)"},
		{"real Fable unchanged", "claude-fable-5-2", "claude-fable-5-2"},
		{"encoded gpt model", "claude-fable-5-dd-o4-tpg", "gpt-4o"},
		{"encoded gemini model", "claude-fable-5-dd-orp-5.2-inimeg", "gemini-2.5-pro"},
		{"empty encoded body unchanged", "claude-fable-5-dd-", "claude-fable-5-dd-"},
		{"preserves thinking suffix", "claude-fable-5-dd-o4-tpg(high)", "gpt-4o(high)"},
		{"round trip", modelcatalog.ClaudeModelID("custom-model-x"), "custom-model-x"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := modelcatalog.ResolveClaudeModelID(tt.id); got != tt.want {
				t.Fatalf("modelcatalog.ResolveClaudeModelID(%q) = %q, want %q", tt.id, got, tt.want)
			}
		})
	}
}
