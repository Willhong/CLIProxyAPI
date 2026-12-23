package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdkconfig "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

const codexLimitBody = `{"error":{"type":"usage_limit_reached","message":"codex limit","resets_in_seconds":3600}}`

type routeStubExecutor struct {
	failOnceStreamExecutor
	provider string
	limit    string
	models   []string
}

type limitedError struct{ body string }

func (e limitedError) Error() string              { return e.body }
func (e limitedError) StatusCode() int            { return http.StatusTooManyRequests }
func (e limitedError) RetryAfter() *time.Duration { d := time.Hour; return &d }

func (e *routeStubExecutor) Identifier() string { return e.provider }

func (e *routeStubExecutor) Execute(_ context.Context, _ *coreauth.Auth, req coreexecutor.Request, _ coreexecutor.Options) (coreexecutor.Response, error) {
	e.models = append(e.models, req.Model)
	if e.limit != "" {
		return coreexecutor.Response{}, limitedError{e.limit}
	}
	return coreexecutor.Response{Payload: []byte(`{"served_by":"` + e.provider + `"}`)}, nil
}

func (e *routeStubExecutor) ExecuteStream(ctx context.Context, a *coreauth.Auth, req coreexecutor.Request, opts coreexecutor.Options) (*coreexecutor.StreamResult, error) {
	resp, err := e.Execute(ctx, a, req, opts)
	if err != nil {
		return nil, err
	}
	ch := make(chan coreexecutor.StreamChunk, 1)
	ch <- coreexecutor.StreamChunk{Payload: append(append([]byte("data: "), resp.Payload...), "\n\n"...)}
	close(ch)
	return &coreexecutor.StreamResult{Chunks: ch}, nil
}

// A Codex client is moved within the very request that reveals the limit, and is
// told about its own limit when the substitute is limited as well.
func TestCodexExhaustedRequestMovesToTheSubstitute(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name, claudeLimit, body, want string
			codexCalls, claudeCalls       int
		}{
			{"substitute answers", "", `{"model":"route-gpt"}`, `"served_by":"claude"`, 1, 2},
			{"substitute limited too", `{"type":"error","error":{"type":"rate_limit_error","message":"claude limit"}}`, `{"model":"route-gpt"}`, "usage_limit_reached", 1, 1},
			{"continues server state", "", `{"model":"route-gpt","previous_response_id":"resp_1"}`, "codex limit", 1, 0},
		} {
			name := tc.name
			if stream {
				name += " streaming"
			}
			t.Run(name, func(t *testing.T) {
				codex := &routeStubExecutor{provider: "codex", limit: codexLimitBody}
				claude := &routeStubExecutor{provider: "claude", limit: tc.claudeLimit}
				manager := coreauth.NewManager(nil, nil, nil)
				manager.RegisterExecutor(codex)
				manager.RegisterExecutor(claude)
				manager.SetConfig(&internalconfig.Config{Routing: internalconfig.RoutingConfig{CodexExhaustedModels: map[string]string{"*": "route-claude"}}})
				for provider, model := range map[string]string{"codex": "route-gpt", "claude": "route-claude"} {
					id := "route-" + provider + "-auth"
					registry.GetGlobalRegistry().RegisterClient(id, provider, []*registry.ModelInfo{{ID: model}})
					t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(id) })
					if _, err := manager.Register(context.Background(), &coreauth.Auth{ID: id, Provider: provider, Status: coreauth.StatusActive, Attributes: map[string]string{coreauth.AttributeAuthKind: coreauth.AuthKindOAuth}}); err != nil {
						t.Fatal(err)
					}
				}
				h := NewBaseAPIHandlers(&sdkconfig.SDKConfig{}, manager)
				send := func() string {
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					c.Request.Header.Set("Originator", "bb")
					ctx := context.WithValue(context.Background(), "gin", c)
					if !stream {
						body, _, errMsg := h.ExecuteWithAuthManager(ctx, "openai-response", "route-gpt", []byte(tc.body), "")
						if errMsg != nil {
							return errMsg.Error.Error()
						}
						return string(body)
					}
					data, _, errs := h.ExecuteStreamWithAuthManager(ctx, "openai-response", "route-gpt", []byte(tc.body), "")
					var out strings.Builder
					for data != nil || errs != nil {
						select {
						case chunk, ok := <-data:
							if !ok {
								data = nil
							}
							out.Write(chunk)
						case errMsg, ok := <-errs:
							if !ok {
								errs = nil
							} else if errMsg != nil {
								out.WriteString(errMsg.Error.Error())
							}
						}
					}
					return out.String()
				}
				if got := send(); !strings.Contains(got, tc.want) {
					t.Fatalf("first answer = %q, want %q", got, tc.want)
				}
				second := send()
				moves := tc.claudeLimit == "" && tc.claudeCalls > 0
				if moves && !strings.Contains(second, `"served_by":"claude"`) {
					t.Fatalf("later answer = %q, want the substitute", second)
				}
				if !moves && !strings.Contains(second, "usage_limit_reached") {
					t.Fatalf("later answer = %q, want the Codex limit", second)
				}
				if len(codex.models) != tc.codexCalls || len(claude.models) != tc.claudeCalls {
					t.Fatalf("calls codex=%v claude=%v, want %d and %d", codex.models, claude.models, tc.codexCalls, tc.claudeCalls)
				}
				for _, model := range claude.models {
					if model != "route-claude" {
						t.Fatalf("substitute received model %q", model)
					}
				}
			})
		}
	}
}
