package auth

import (
	"net/http"
	"strings"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// CodexExhaustedRoute returns the configured substitute for a Codex client's model
// while every Codex credential that could serve it has used up its usage limit.
// The provider is empty when the request should take its normal path, including
// when no substitute credential is ready: the client then sees the usage limit.
func (m *Manager) CodexExhaustedRoute(headers http.Header, model string) (provider, target string) {
	if m == nil || m.HomeEnabled() || !isCodexClientRequest(headers) {
		return "", ""
	}
	target = codexExhaustedTarget(m.runtimeConfig.Load().(*internalconfig.Config).Routing.CodexExhaustedModels, model)
	if target == "" || sameCanonicalModelKey(target, model) {
		return "", ""
	}
	now := time.Now()
	models := registry.GetGlobalRegistry()
	m.mu.RLock()
	defer m.mu.RUnlock()

	exhausted := false
	for _, a := range m.auths {
		if a == nil || a.Disabled || a.Status == StatusDisabled || !m.authSupportsRouteModel(models, a, model) {
			continue
		}
		if isSubscriptionFallback(a) && !fallbackServesClient(a, headers) {
			continue
		}
		if canonicalSchedulingProvider(a.Provider) != "codex" || !m.codexUsageLimited(a, model, now) {
			return "", ""
		}
		exhausted = true
	}
	if !exhausted {
		return "", ""
	}
	for _, a := range m.auths {
		// A linked paid key only backs its own subscription, never another provider.
		if a == nil || a.Disabled || a.Status == StatusDisabled || isSubscriptionFallback(a) || !m.authSupportsRouteModel(models, a, target) {
			continue
		}
		candidate := canonicalSchedulingProvider(a.Provider)
		if candidate == "codex" {
			continue
		}
		if blocked, _, _ := isAuthBlockedForModel(a, m.selectionModelForAuth(a, target), now); blocked {
			continue
		}
		if provider == "" || candidate < provider {
			provider = candidate
		}
	}
	if provider == "" {
		return "", ""
	}
	return provider, target
}

func (m *Manager) codexUsageLimited(a *Auth, model string, now time.Time) bool {
	blocked, reason, _ := isAuthBlockedForModel(a, m.selectionModelForAuth(a, model), now)
	if !blocked || reason != blockReasonCooldown {
		return false
	}
	_, limited := codexUsageLimitCause(latestCandidateErrorForModel([]*Auth{a}, func(candidate *Auth) string {
		return m.selectionModelForAuth(candidate, model)
	}))
	return limited
}

// codexExhaustedTarget prefers an exact model entry over the "*" entry. An exact
// entry with an empty target keeps that model on its normal path.
func codexExhaustedTarget(routes map[string]string, model string) string {
	key := canonicalModelKey(model)
	for name, target := range routes {
		if name != "*" && strings.EqualFold(canonicalModelKey(name), key) {
			return strings.TrimSpace(target)
		}
	}
	return strings.TrimSpace(routes["*"])
}
