package auth

import (
	"github.com/MoeForge/moego/json"
	"testing"
	"time"
)

func cooldownBody(t *testing.T, err error) map[string]any {
	t.Helper()
	var body struct {
		Error map[string]any `json:"error"`
	}
	if errJSON := json.Unmarshal([]byte(err.Error()), &body); errJSON != nil {
		t.Fatalf("cooldown body is not JSON: %v", errJSON)
	}
	return body.Error
}

func TestCooldownFromCodexUsageLimitTellsClientsTheLimitIsReached(t *testing.T) {
	cause := &Error{HTTPStatus: 429, Message: `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"pro","resets_at":1,"resets_in_seconds":1}}`}
	before := time.Now().Add(85 * time.Hour).Unix()
	got := cooldownBody(t, newModelCooldownErrorWithCause("gpt-6.3-astra", "codex", 85*time.Hour, cause))

	if got["type"] != "usage_limit_reached" || got["code"] != "model_cooldown" || got["plan_type"] != "pro" {
		t.Fatalf("unexpected identity fields: %v", got)
	}
	if got["resets_in_seconds"] != float64(85*3600) {
		t.Fatalf("resets_in_seconds = %v, want the remaining cooldown", got["resets_in_seconds"])
	}
	if at, _ := got["resets_at"].(float64); int64(at) < before || int64(at) > before+5 {
		t.Fatalf("resets_at = %v, want about %d", got["resets_at"], before)
	}
}

func TestCooldownFromOtherCausesKeepsItsShape(t *testing.T) {
	limit := &Error{HTTPStatus: 429, Message: `{"error":{"type":"usage_limit_reached","message":"limit"}}`}
	for name, err := range map[string]error{
		"no cause":        newModelCooldownError("gpt-6.3-astra", "codex", time.Minute),
		"plain text":      newModelCooldownErrorWithCause("gpt-6.3-astra", "codex", time.Minute, &Error{HTTPStatus: 429, Message: "slow down {"}),
		"transient limit": newModelCooldownErrorWithCause("gpt-6.3-astra", "codex", time.Minute, &Error{HTTPStatus: 429, Message: `{"error":{"type":"rate_limit_error","message":"slow down"}}`}),
		"claude":          newModelCooldownErrorWithCause("claude-opus-5-6", "claude", time.Minute, limit),
	} {
		got := cooldownBody(t, err)
		for _, field := range []string{"type", "resets_at", "resets_in_seconds", "plan_type"} {
			if _, ok := got[field]; ok {
				t.Errorf("%s: unexpected %s in %v", name, field, got)
			}
		}
	}
}
