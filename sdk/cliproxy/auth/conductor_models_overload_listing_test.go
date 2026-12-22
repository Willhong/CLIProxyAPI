package auth

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

const overloadListingBody = `{"error":{"message":"Our servers are currently overloaded. Please try again later.","type":"service_unavailable_error","param":null,"code":"server_is_overloaded","headers":{"retry-after":"344","retry-after-ms":"344000"}},"sequence_number":136}`

// An upstream overload is temporary, like a quota cooldown. With a single credential the
// model must stay in every catalog while requests keep being held back until the cooldown ends.
func TestManager_OverloadCooldownKeepsSoleCredentialModelListed(t *testing.T) {
	const model = "gpt-overload-listing"
	m := NewManager(nil, nil, nil)
	auth := &Auth{ID: "codex-overload-listing", Provider: "codex", Status: StatusActive}
	if _, errRegister := m.Register(context.Background(), auth); errRegister != nil {
		t.Fatalf("register auth: %v", errRegister)
	}
	reg := registry.GetGlobalRegistry()
	reg.RegisterClient(auth.ID, "codex", []*registry.ModelInfo{{ID: model, OwnedBy: "openai", Created: time.Now().Unix()}})
	t.Cleanup(func() { reg.UnregisterClient(auth.ID) })

	retryAfter := 344 * time.Second
	m.MarkResult(context.Background(), Result{
		AuthID:     auth.ID,
		Provider:   "codex",
		Model:      model,
		Success:    false,
		RetryAfter: &retryAfter,
		Error:      &Error{HTTPStatus: http.StatusBadGateway, Message: overloadListingBody},
	})

	snap, ok := m.GetByID(auth.ID)
	if !ok || snap == nil {
		t.Fatal("expected auth snapshot after MarkResult")
	}
	if blocked, _, _ := isAuthBlockedForModel(snap, model, time.Now()); !blocked {
		t.Fatal("expected the overloaded model to stay blocked for selection during the cooldown")
	}
	if !reg.IsModelSuspendedForClient(auth.ID, model) {
		t.Fatal("expected the overloaded model to stay suspended for the credential")
	}
	if !openAIListedModelSet(reg.GetAvailableModels("openai"))[model] {
		t.Error("/v1/models dropped the model during an upstream overload")
	}
	listedByProvider := false
	for _, info := range reg.GetAvailableModelsByProvider("codex") {
		listedByProvider = listedByProvider || info.ID == model
	}
	if !listedByProvider {
		t.Error("provider catalog dropped the model during an upstream overload")
	}

	// A disabled credential still hides the model, even with an overload on record.
	disabled := snap.Clone()
	disabled.Disabled = true
	disabled.Status = StatusDisabled
	if proj := m.clientModelProjectionForAuth(disabled, model, time.Now()); proj.SuspendReason != "disabled" {
		t.Errorf("disabled credential projected reason %q, want disabled", proj.SuspendReason)
	}
}
