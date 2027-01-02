package modelcatalog

import "strings"

// Claude Code groups IDs containing the Fable family name with native Fable models.
// Only accept the old prefix on input so saved selections continue to work.
const (
	claudeExternalPrefix = "claude-external-dd-"
	claudeLegacyPrefix   = "claude-fable-5-dd-"
)

// ClaudeModelID returns the ID to publish in a Claude-compatible model list.
func ClaudeModelID(id string) string {
	if id == "" || strings.HasPrefix(id, "claude-") {
		return id
	}
	return claudeExternalPrefix + reverseModelID(id)
}

// ResolveClaudeModelID maps current and saved aliases to the original routing ID.
func ResolveClaudeModelID(id string) string {
	encoded, ok := strings.CutPrefix(id, claudeExternalPrefix)
	if !ok {
		encoded, ok = strings.CutPrefix(id, claudeLegacyPrefix)
		if !ok {
			return id
		}
	}
	// Clients append thinking levels to the alias, not the underlying ID.
	var suffix string
	if i := strings.LastIndexByte(encoded, '('); i >= 0 && strings.HasSuffix(encoded, ")") {
		encoded, suffix = encoded[:i], encoded[i:]
	}
	if encoded == "" {
		return id
	}
	return reverseModelID(encoded) + suffix
}

func reverseModelID(id string) string {
	runes := []rune(id)
	for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
		runes[i], runes[j] = runes[j], runes[i]
	}
	return string(runes)
}
