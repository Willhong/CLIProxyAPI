package auth

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

const codexAvailable = `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":0},"secondary_window":{"used_percent":20}}}`
const claudeAvailable = `{"five_hour":{"utilization":0},"seven_day":{"utilization":20}}`

type recoveryExecutor struct {
	schedulerTestExecutor
	usage func(context.Context, *http.Request) (*http.Response, error)
}

func (e *recoveryExecutor) HttpRequest(ctx context.Context, a *Auth, req *http.Request) (*http.Response, error) {
	if a.ID != "subscription" || req.Method != http.MethodGet || req.Body != nil {
		panic("unexpected non-usage request")
	}
	return e.usage(ctx, req)
}

func (e *recoveryExecutor) Execute(_ context.Context, a *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (cliproxyexecutor.Response, error) {
	return cliproxyexecutor.Response{Payload: []byte(a.ID)}, nil
}

func usageResponse(body string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}
}

func recoveryManager(t *testing.T, provider string, e *recoveryExecutor) (*Manager, context.Context, cliproxyexecutor.Options) {
	t.Helper()
	m, ctx, opts := reviewFallback(t, provider)
	m.SetRetryConfig(0, 0, 0)
	a, _ := m.GetByID("subscription")
	a.Metadata = map[string]any{"access_token": "test-only", "account_id": "test-account", "expired": time.Now().Add(30 * 24 * time.Hour).Format(time.RFC3339)}
	if _, err := m.Update(ctx, a); err != nil {
		t.Fatal(err)
	}
	e.provider = provider
	m.RegisterExecutor(e)
	return m, ctx, opts
}

func TestSubscriptionEarlyResetReturnsNextRequestToSubscription(t *testing.T) {
	withQuotaCooldownEnabled(t)
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var checks int
				e := &recoveryExecutor{usage: func(_ context.Context, req *http.Request) (*http.Response, error) {
					checks++
					if provider == "codex" {
						if req.URL.String() != "https://chatgpt.com/backend-api/wham/usage" || req.Header.Get("Chatgpt-Account-Id") != "test-account" {
							t.Error("wrong Codex usage request")
						}
						return usageResponse(codexAvailable), nil
					}
					if req.URL.String() != "https://api.anthropic.com/api/oauth/usage" || req.Header.Get("anthropic-beta") != "oauth-2025-04-20" {
						t.Error("wrong Claude usage request")
					}
					return usageResponse(claudeAvailable), nil
				}}
				m, ctx, opts := recoveryManager(t, provider, e)
				store := &recordingCooldownStateStore{}
				m.SetCooldownStateStore(store)
				request := func(want string) {
					t.Helper()
					got, err := m.Execute(ctx, []string{provider}, cliproxyexecutor.Request{Model: "fallback-model"}, opts)
					if err != nil || string(got.Payload) != want {
						t.Fatalf("want %s, got %s, err=%v (usage checks: %d)", want, got.Payload, err, checks)
					}
				}
				request("subscription")
				m.StartAutoRefresh(ctx, 15*time.Minute)
				defer m.StopAutoRefresh()
				synctest.Wait()
				before, _ := m.GetByID("subscription")
				rejectSubscription(m, before, true)
				if len(store.savedRecords()) == 0 {
					t.Fatal("expected a persisted one-hour cooldown")
				}
				request("paid")
				<-time.After(5 * time.Minute)
				synctest.Wait()
				request("subscription")
				if len(store.savedRecords()) != 0 || registry.GetGlobalRegistry().IsModelQuotaExceededForClient("subscription", "fallback-model") {
					t.Fatal("cooldown still published")
				}
				<-time.After(5 * time.Minute)
				synctest.Wait()
				if checks != 1 {
					t.Fatalf("expected one usage check while exhausted, got %d", checks)
				}
			})
		})
	}
}

func TestSubscriptionEarlyResetWithoutPaidFallback(t *testing.T) {
	withQuotaCooldownEnabled(t)
	for _, provider := range []string{"codex", "claude"} {
		for _, credential := range []bool{true, false} {
			scope := "model"
			if credential {
				scope = "credential"
			}
			t.Run(provider+"/"+scope, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					body := codexAvailable
					if provider == "claude" {
						body = claudeAvailable
					}
					e := &recoveryExecutor{usage: func(context.Context, *http.Request) (*http.Response, error) { return usageResponse(body), nil }}
					m, ctx, opts := recoveryManager(t, provider, e)
					paid, _ := m.GetByID("paid")
					paid.Attributes["subscription_fallback_enabled"] = "false"
					if _, err := m.Update(ctx, paid); err != nil {
						t.Fatal(err)
					}
					if provider == "codex" {
						opts.Headers.Set("Originator", "bb")
					}
					a, _ := m.GetByID("subscription")
					rejectSubscription(m, a, credential)
					req := cliproxyexecutor.Request{Model: "fallback-model"}
					if _, err := m.Execute(ctx, []string{provider}, req, opts); err == nil {
						t.Fatal("expected initial cooldown")
					}
					m.StartAutoRefresh(ctx, 15*time.Minute)
					defer m.StopAutoRefresh()
					synctest.Wait()
					after, _ := m.GetByID(a.ID)
					if after.Success != a.Success || after.InferenceVerified || !IsAuthAvailableForModel(after, req.Model, time.Now()) {
						t.Fatal("usage check must restore routing without counting inference")
					}
					got, err := m.Execute(ctx, []string{provider}, req, opts)
					if err != nil || string(got.Payload) != "subscription" {
						t.Fatalf("did not recover: %s %v", got.Payload, err)
					}
				})
			})
		}
	}
}

func rejectSubscription(m *Manager, a *Auth, credential bool) {
	ctx := logging.WithFreshResponseHeadersHolder(context.Background())
	message := `{"error":{"type":"usage_limit_reached"}}`
	if a.Provider == "claude" {
		message = `{"error":{"type":"rate_limit_error"}}`
		logging.SetResponseHeaders(ctx, http.Header{"Anthropic-Ratelimit-Unified-7d-Status": {"rejected"}, "Retry-After": {"3600"}})
	}
	retry := time.Hour
	m.MarkResult(ctx, Result{AuthID: a.ID, Provider: a.Provider, CredentialVersion: a.CredentialVersion, RegistrationEpoch: a.RegistrationEpoch, Model: "fallback-model", CredentialScope: credential, RetryAfter: &retry, Error: &Error{HTTPStatus: 429, Message: message}})
}

func TestSubscriptionEarlyResetRequiresConfirmedAvailability(t *testing.T) {
	withQuotaCooldownEnabled(t)
	for _, tc := range []struct {
		name, provider, body string
		status               int
	}{
		{"still rejected", "codex", strings.Replace(codexAvailable, `"allowed":true`, `"allowed":false`, 1), 200},
		{"still full", "codex", strings.Replace(codexAvailable, `"limit_reached":false`, `"limit_reached":true`, 1), 200},
		{"weekly full", "codex", strings.Replace(codexAvailable, ":20", ":100", 1), 200},
		{"missing quota", "codex", `{}`, 200},
		{"invalid JSON", "codex", codexAvailable + "x", 200},
		{"unauthorized", "codex", codexAvailable, 401},
		{"transport failure", "codex", "", 0},
		{"rolling full", "claude", `{"five_hour":{"utilization":100},"seven_day":{"utilization":0}}`, 200},
		{"weekly full", "claude", `{"five_hour":{"utilization":0},"seven_day":{"utilization":100}}`, 200},
		{"missing weekly", "claude", `{"five_hour":{"utilization":0}}`, 200},
		{"null usage", "claude", `{"five_hour":{"utilization":null},"seven_day":{"utilization":1}}`, 200},
	} {
		t.Run(tc.provider+"/"+tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				checks := 0
				e := &recoveryExecutor{usage: func(context.Context, *http.Request) (*http.Response, error) {
					checks++
					if checks > 1 {
						if tc.provider == "claude" {
							return usageResponse(claudeAvailable), nil
						}
						return usageResponse(codexAvailable), nil
					}
					if tc.status == 0 {
						return nil, io.ErrUnexpectedEOF
					}
					resp := usageResponse(tc.body)
					resp.StatusCode = tc.status
					return resp, nil
				}}
				m, ctx, _ := recoveryManager(t, tc.provider, e)
				a, _ := m.GetByID("subscription")
				rejectSubscription(m, a, true)
				before, _ := m.GetByID(a.ID)
				m.StartAutoRefresh(ctx, 15*time.Minute)
				defer m.StopAutoRefresh()
				synctest.Wait()
				after, _ := m.GetByID(a.ID)
				if checks != 1 || !after.Quota.Exceeded || !after.NextRetryAfter.Equal(before.NextRetryAfter) || after.Failed != before.Failed {
					t.Fatal("unconfirmed recovery changed cooldown or accounting")
				}
				<-time.After(5 * time.Minute)
				synctest.Wait()
				after, _ = m.GetByID(a.ID)
				if checks != 2 || after.Quota.Exceeded {
					t.Fatal("next valid snapshot did not restore quota")
				}
			})
		})
	}
}

func TestSubscriptionEarlyResetPreservesNewerRejection(t *testing.T) {
	withQuotaCooldownEnabled(t)
	synctest.Test(t, func(t *testing.T) {
		finish := make(chan struct{})
		checks := 0
		e := &recoveryExecutor{usage: func(ctx context.Context, _ *http.Request) (*http.Response, error) {
			checks++
			select {
			case <-finish:
				return usageResponse(codexAvailable), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		m, ctx, _ := recoveryManager(t, "codex", e)
		a, _ := m.GetByID("subscription")
		rejectSubscription(m, a, true)
		m.StartAutoRefresh(ctx, 15*time.Minute)
		defer m.StopAutoRefresh()
		<-time.After(6 * time.Minute)
		synctest.Wait()
		if checks != 1 {
			t.Fatalf("expected a single outstanding probe, got %d", checks)
		}
		rejectSubscription(m, a, true)
		newer, _ := m.GetByID(a.ID)
		close(finish)
		synctest.Wait()
		after, _ := m.GetByID(a.ID)
		if !after.Quota.Exceeded || !after.NextRetryAfter.Equal(newer.NextRetryAfter) {
			t.Fatal("stale usage released newer cooldown")
		}
	})
}

func TestSubscriptionEarlyResetPreservesOtherCooldowns(t *testing.T) {
	withQuotaCooldownEnabled(t)
	synctest.Test(t, func(t *testing.T) {
		e := &recoveryExecutor{usage: func(context.Context, *http.Request) (*http.Response, error) {
			return usageResponse(codexAvailable), nil
		}}
		m, ctx, _ := recoveryManager(t, "codex", e)
		a, _ := m.GetByID("subscription")
		retry := 30 * time.Minute
		m.MarkResult(ctx, Result{AuthID: a.ID, Provider: a.Provider, CredentialVersion: a.CredentialVersion, Model: "other", RetryAfter: &retry, Error: &Error{HTTPStatus: 429, Message: `{"error":{"type":"rate_limit_error"}}`}})
		blocked, _ := m.GetByID(a.ID)
		deadline := blocked.ModelStates["other"].NextRetryAfter
		rejectSubscription(m, a, true)
		m.StartAutoRefresh(ctx, 15*time.Minute)
		defer m.StopAutoRefresh()
		synctest.Wait()
		after, _ := m.GetByID(a.ID)
		if !IsAuthAvailableForModel(after, "fallback-model", time.Now()) || IsAuthAvailableForModel(after, "other", time.Now()) || !after.ModelStates["other"].NextRetryAfter.Equal(deadline) {
			t.Fatal("independent rate limit must survive subscription recovery")
		}
	})
}

func TestSubscriptionEarlyResetChecksFableAllowanceNotCredits(t *testing.T) {
	withQuotaCooldownEnabled(t)
	synctest.Test(t, func(t *testing.T) {
		usage := `{"five_hour":{"utilization":0},"seven_day":{"utilization":0},"iguana_necktie":{"utilization":0,"limit_dollars":100},"limits":[{"kind":"weekly_scoped","scope":{"model":{"display_name":"Fable 5"}},"is_active":true,"percent":100}]}`
		e := &recoveryExecutor{usage: func(context.Context, *http.Request) (*http.Response, error) { return usageResponse(usage), nil }}
		m, ctx, _ := recoveryManager(t, "claude", e)
		a, _ := m.GetByID("subscription")
		ctx = logging.WithFreshResponseHeadersHolder(ctx)
		logging.SetResponseHeaders(ctx, http.Header{"Anthropic-Ratelimit-Unified-7d_oi-Status": {"rejected"}})
		retry := time.Hour
		m.MarkResult(ctx, Result{AuthID: a.ID, Provider: a.Provider, CredentialVersion: a.CredentialVersion, Model: "fallback-model", RetryAfter: &retry, Error: &Error{HTTPStatus: 429, Message: "weekly scoped limit"}})
		m.StartAutoRefresh(ctx, 15*time.Minute)
		defer m.StopAutoRefresh()
		synctest.Wait()
		after, _ := m.GetByID(a.ID)
		if IsAuthAvailableForModel(after, "fallback-model", time.Now()) {
			t.Fatal("credit balance incorrectly released exhausted Fable quota")
		}
		usage = strings.Replace(usage, `"percent":100`, `"percent":0`, 1)
		<-time.After(5 * time.Minute)
		synctest.Wait()
		after, _ = m.GetByID(a.ID)
		if !IsAuthAvailableForModel(after, "fallback-model", time.Now()) {
			t.Fatal("active Fable window recovered but model stayed blocked")
		}
	})
}

func TestSubscriptionEarlyResetProviderWindows(t *testing.T) {
	withQuotaCooldownEnabled(t)
	for _, tc := range []struct {
		name, provider, body string
		reload, available    bool
	}{
		{"single Codex window", "codex", `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":35},"secondary_window":null}}`, false, true},
		{"reload while checking Codex", "codex", `{"rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":35},"secondary_window":null}}`, true, true},
		{"weekly only exhausted", "claude", `{"five_hour":null,"seven_day":{"utilization":100},"limits":[{"kind":"weekly_all","percent":100},{"kind":"weekly_scoped","percent":7}]}`, false, false},
		{"weekly only recovered", "claude", `{"five_hour":null,"seven_day":{"utilization":0},"limits":[{"kind":"weekly_all","percent":0},{"kind":"weekly_scoped","percent":7}]}`, false, true},
		{"weekly disagreement", "claude", `{"five_hour":null,"seven_day":{"utilization":0},"limits":[{"kind":"weekly_all","percent":100}]}`, false, false},
		{"session still exhausted", "claude", `{"five_hour":null,"seven_day":{"utilization":0},"limits":[{"kind":"weekly_all","percent":0},{"kind":"session","percent":100}]}`, false, false},
		{"missing rolling quota", "claude", `{"seven_day":{"utilization":0}}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				finish := make(chan struct{})
				e := &recoveryExecutor{usage: func(ctx context.Context, _ *http.Request) (*http.Response, error) {
					select {
					case <-finish:
						return usageResponse(tc.body), nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}}
				m, ctx, _ := recoveryManager(t, tc.provider, e)
				a, _ := m.GetByID("subscription")
				rejectSubscription(m, a, true)
				m.StartAutoRefresh(ctx, 15*time.Minute)
				defer m.StopAutoRefresh()
				synctest.Wait()
				if tc.reload {
					current, _ := m.GetByID(a.ID)
					if _, err := m.Update(ctx, current); err != nil {
						t.Fatal(err)
					}
				}
				close(finish)
				synctest.Wait()
				after, _ := m.GetByID(a.ID)
				if got := IsAuthAvailableForModel(after, "fallback-model", time.Now()); got != tc.available {
					t.Fatalf("routable=%v, want %v", got, tc.available)
				}
			})
		})
	}
}

func TestSubscriptionEarlyResetAcrossWatcherRegistration(t *testing.T) {
	withQuotaCooldownEnabled(t)
	for _, tc := range []string{"file metadata", "another account", "new rejection"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				finish := make(chan struct{})
				e := &recoveryExecutor{usage: func(ctx context.Context, _ *http.Request) (*http.Response, error) {
					select {
					case <-finish:
						return usageResponse(codexAvailable), nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}}
				m, ctx, _ := recoveryManager(t, "codex", e)
				a, _ := m.GetByID("subscription")
				rejectSubscription(m, a, true)
				m.StartAutoRefresh(ctx, 15*time.Minute)
				defer m.StopAutoRefresh()
				synctest.Wait()
				if tc == "new rejection" {
					rejectSubscription(m, a, true)
				}
				// The initial file watcher enriches attributes without replacing the token.
				path := filepath.Join(t.TempDir(), "subscription.json")
				data := []byte(`{"type":"codex"}`)
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				a.Attributes[AttributePath] = path
				a.Attributes[AttributeSourceBackend] = AuthSourceFile
				if tc == "another account" {
					a.Metadata["account_id"] = "another-account"
				}
				// The watcher publishes an unversioned snapshot, not a runtime clone.
				a.Generation, a.RegistrationEpoch, a.CredentialVersion = 0, 0, 0
				a.BindFileSnapshot(path, data)
				if !a.HasFileSnapshot() {
					t.Fatal("expected an unversioned watcher snapshot")
				}
				if _, err := m.Update(WithSkipPersist(ctx), a); err != nil {
					t.Fatal(err)
				}
				current, _ := m.GetByID(a.ID)
				if current.Attributes[AttributePath] != path || !current.Quota.Exceeded {
					t.Fatal("file update did not preserve cooldown")
				}
				close(finish)
				synctest.Wait()
				after, _ := m.GetByID(a.ID)
				if got, want := IsAuthAvailableForModel(after, "fallback-model", time.Now()), tc == "file metadata"; got != want {
					t.Fatalf("routable=%v, want %v", got, want)
				}
			})
		})
	}
}

func TestSubscriptionEarlyResetRestoredCooldown(t *testing.T) {
	withQuotaCooldownEnabled(t)
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := NewFileCooldownStateStore(t.TempDir())
				m, ctx, _ := recoveryManager(t, provider, &recoveryExecutor{})
				m.SetCooldownStateStore(store)
				a, _ := m.GetByID("subscription")
				rejectSubscription(m, a, true)
				e := &recoveryExecutor{usage: func(context.Context, *http.Request) (*http.Response, error) {
					if provider == "claude" {
						return usageResponse(claudeAvailable), nil
					}
					return usageResponse(codexAvailable), nil
				}}
				restarted, ctx, _ := recoveryManager(t, provider, e)
				restarted.SetCooldownStateStore(store)
				if err := restarted.RestoreCooldownStates(ctx); err != nil {
					t.Fatal(err)
				}
				before, _ := restarted.GetByID(a.ID)
				if IsAuthAvailableForModel(before, "fallback-model", time.Now()) {
					t.Fatal("expected restored cooldown")
				}
				restarted.StartAutoRefresh(ctx, 15*time.Minute)
				defer restarted.StopAutoRefresh()
				synctest.Wait()
				after, _ := restarted.GetByID(a.ID)
				records, err := store.Load(ctx)
				if err != nil || len(records) != 0 || !IsAuthAvailableForModel(after, "fallback-model", time.Now()) {
					t.Fatalf("restored cooldown not released: %d records, %v", len(records), err)
				}
			})
		})
	}
}

func TestSubscriptionManualResetRevokesPaidFallback(t *testing.T) {
	withQuotaCooldownEnabled(t)
	m, ctx, opts := reviewFallback(t, "codex")
	exhaustFallback(t, m, "subscription")
	if _, _, err := m.ResetQuota(ctx, "subscription"); err != nil {
		t.Fatal(err)
	}
	a, _, err := m.pickNext(ctx, "codex", "fallback-model", opts, nil)
	if err != nil || a.ID != "subscription" {
		t.Fatalf("manual reset did not restore subscription: %v", err)
	}
}
