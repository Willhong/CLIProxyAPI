package auth

import (
	"context"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	log "github.com/sirupsen/logrus"
)

const subscriptionUsageInterval = 5 * time.Minute

// Usage checks are independent of token renewal and user traffic. One slow
// provider must not block refresh workers or create overlapping checks.
func (l *authAutoRefreshLoop) watchSubscriptionUsage(ctx context.Context) {
	m := l.manager
	ticker := time.NewTicker(subscriptionUsageInterval)
	defer ticker.Stop()
	pending := make(map[string]bool)
	done := make(chan string)
	var queue []string
	scan := func() {
		if ctx.Err() != nil || m.HomeEnabled() || m.hasPluginScheduler() {
			return
		}
		now := time.Now()
		m.mu.RLock()
		defer m.mu.RUnlock()
		for id, a := range m.auths {
			if !pending[id] && needsSubscriptionUsage(a, now) {
				pending[id] = true
				queue = append(queue, id)
			}
		}
	}
	scan()
	for ctx.Err() == nil {
		for len(queue) > 0 && len(pending)-len(queue) < l.concurrency {
			id := queue[0]
			queue = queue[1:]
			seq := m.nextExecutionSeq()
			a, _ := m.GetByID(id)
			if !needsSubscriptionUsage(a, time.Now()) || m.HomeEnabled() || m.hasPluginScheduler() {
				delete(pending, id)
				continue
			}
			exec, ok := m.Executor(executorKeyFromAuth(a))
			if !ok {
				delete(pending, id)
				continue
			}
			go func() {
				m.checkSubscriptionUsage(ctx, a, exec, seq)
				select {
				case done <- id:
				case <-ctx.Done():
				}
			}()
		}
		select {
		case <-ctx.Done():
			return
		case id := <-done:
			delete(pending, id)
		case <-ticker.C:
			scan()
		}
	}
}

func needsSubscriptionUsage(a *Auth, now time.Time) bool {
	if a == nil || a.Disabled || a.Status == StatusDisabled || a.RequiresSignIn || !a.hasActiveQuotaBlock(now) {
		return false
	}
	provider := executorKeyFromAuth(a)
	if provider != "claude" && provider != "codex" {
		return false
	}
	if IsPluginVirtualAuth(a) || a.AuthKind() != AuthKindOAuth || authAttribute(a, AttributeAPIKey) != "" ||
		authAttribute(a, "base_url") != "" || authMetadataString(a, "base_url") != "" || authMetadataString(a, "access_token") == "" ||
		hasUnauthorizedAuthFailure(a) || a.credentialRetryAfter.After(now) || effectiveAuthForceUntil(a).After(now) {
		return false
	}
	if expiry, ok := a.OuterAccessTokenExpirationTime(); ok && !expiry.After(now) {
		return false
	}
	if a.Quota.Exceeded && a.Quota.Reason == "credential_quota" && a.Quota.NextRecoverAt.After(now) {
		return !effectiveCredQuotaForceUntil(a).After(now) && subscriptionLimit(provider, a.Quota, a.LastError)
	}
	for _, state := range a.ModelStates {
		if recoverableSubscriptionModel(provider, state, now) {
			return true
		}
	}
	return false
}

func recoverableSubscriptionModel(provider string, state *ModelState, now time.Time) bool {
	return state != nil && state.Status != StatusDisabled && !state.credentialQuotaPropagated &&
		state.Quota.Reason == "quota" && state.Quota.Exceeded && state.Quota.NextRecoverAt.After(now) &&
		!effectiveModelForceUntil(state).After(now) && !state.nonQuotaCooldownUntil.After(now) &&
		subscriptionLimit(provider, state.Quota, state.LastError)
}

// A generic 429, billing failure or overload is not a subscription limit.
func subscriptionLimit(provider string, q QuotaState, cause *Error) bool {
	if isForceCooldownError(cause) || (cause != nil && cause.HTTPStatus != http.StatusTooManyRequests) {
		return false
	}
	if provider == "claude" {
		for key, value := range q.cooldownSignals {
			if _, ok := claudeUnifiedWindowName(key); ok && strings.EqualFold(value, "rejected") {
				return true
			}
		}
		return false
	}
	if cause == nil || !ojson.Valid(cause.Message) {
		return false
	}
	for _, path := range []string{"error.type", "type", "body.error.type", "response.error.type"} {
		if ojson.Get(cause.Message, path).String() == "usage_limit_reached" {
			switch ojson.Get(cause.Message, strings.TrimSuffix(path, "type")+"code").String() {
			case "insufficient_quota", "credit_balance_exhausted", "subscription_sharing_usage_limit_exceeded":
				return false
			}
			return true
		}
	}
	return false
}

func (m *Manager) checkSubscriptionUsage(ctx context.Context, a *Auth, exec ProviderExecutor, seq uint64) {
	provider := executorKeyFromAuth(a)
	endpoint := "https://api.anthropic.com/api/oauth/usage"
	if provider == "codex" {
		endpoint = "https://chatgpt.com/backend-api/wham/usage"
		ctx = WithCodexClientRequest(ctx, true)
	}
	ctx = m.WithAuthTransport(ctx, a)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil || ctx.Err() != nil {
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	if provider == "claude" {
		req.Header.Set("Anthropic-Beta", "oauth-2025-04-20")
	} else if account := authMetadataString(a, "account_id"); account != "" {
		req.Header.Set("Chatgpt-Account-Id", account)
	}
	resp, err := exec.HttpRequest(ctx, a, req)
	if resp == nil || resp.Body == nil {
		log.WithField("provider", provider).Debug("subscription usage lookup unavailable; keeping cooldown")
		return
	}
	defer func() {
		if errClose := resp.Body.Close(); errClose != nil {
			log.WithField("provider", provider).Debug("failed to close subscription usage response")
		}
	}()
	if err != nil || resp.StatusCode != http.StatusOK || ctx.Err() != nil {
		log.WithFields(log.Fields{"provider": provider, "status": resp.StatusCode}).Debug("subscription usage lookup failed; keeping cooldown")
		return
	}
	const maxUsageBytes = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUsageBytes+1))
	if err != nil || len(body) > maxUsageBytes || !ojson.ValidBytes(body) {
		return
	}
	usage := ojson.ParseBytes(body)
	if !usage.IsObject() || usage.Get("error").Exists() {
		return
	}
	m.applySubscriptionUsage(ctx, a, usage, seq)
}

func belowSubscriptionLimit(value ojson.Result) bool {
	return value.Type == ojson.Number && value.Float() >= 0 && value.Float() < 100
}

// The legacy Fable field can also describe a dollar-denominated credit pool.
// Prefer an active weekly model window and never use cash as quota evidence.
func fableUsageAvailable(usage ojson.Result) bool {
	for _, limit := range usage.Get("limits").Array() {
		if limit.Get("kind").String() != "weekly_scoped" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(limit.Get("scope.model.display_name").String())) {
		case "fable", "fable 5":
			if limit.Get("is_active").Type == ojson.True {
				return belowSubscriptionLimit(limit.Get("percent"))
			}
		}
	}
	legacy := usage.Get("iguana_necktie")
	for _, key := range []string{"limit_dollars", "used_dollars", "remaining_dollars"} {
		if legacy.Get(key).Type != ojson.Null {
			return false
		}
	}
	return belowSubscriptionLimit(legacy.Get("utilization"))
}

// A weekly-only plan can report five_hour: null. Require a corroborating
// weekly_all reading and never interpret missing data as a reset of a 5h block.
func claudeSharedUsageAvailable(usage ojson.Result, q QuotaState) bool {
	if !belowSubscriptionLimit(usage.Get("seven_day.utilization")) {
		return false
	}
	weeklyConfirmed := false
	for _, limit := range usage.Get("limits").Array() {
		switch limit.Get("kind").String() {
		case "weekly_all":
			if !belowSubscriptionLimit(limit.Get("percent")) {
				return false
			}
			weeklyConfirmed = true
		case "session":
			if !belowSubscriptionLimit(limit.Get("percent")) {
				return false
			}
		}
	}
	rolling := usage.Get("five_hour")
	if rolling.Type == ojson.Null {
		return rolling.Exists() && weeklyConfirmed && !strings.EqualFold(q.cooldownSignals[claudeUnifiedWindowHeader("5h", "status")], "rejected")
	}
	return belowSubscriptionLimit(rolling.Get("utilization"))
}

func subscriptionAvailable(provider string, usage ojson.Result, q QuotaState) bool {
	if provider == "codex" {
		limit := usage.Get("rate_limit")
		if limit.Get("allowed").Type != ojson.True || limit.Get("limit_reached").Type != ojson.False ||
			!belowSubscriptionLimit(limit.Get("primary_window.used_percent")) {
			return false
		}
		secondary := limit.Get("secondary_window")
		return secondary.Type == ojson.Null || belowSubscriptionLimit(secondary.Get("used_percent"))
	}
	if !claudeSharedUsageAvailable(usage, q) {
		return false
	}
	// Shared windows alone cannot prove recovery of a rejected family window.
	for key, value := range q.cooldownSignals {
		window, ok := claudeUnifiedWindowName(key)
		if !ok || !strings.EqualFold(value, "rejected") {
			continue
		}
		switch window {
		case "5h", "7d":
			continue
		case "7d_oi":
			if !fableUsageAvailable(usage) {
				return false
			}
		default:
			suffix, known := strings.CutPrefix(window, "7d_")
			if !known || !belowSubscriptionLimit(usage.Get("seven_day_"+suffix+".utilization")) {
				return false
			}
		}
	}
	return true
}

// A watcher can enrich file attributes while the GET is in flight. Compare
// the account and the rejection being checked, not the entire auth generation.
// A newer 429 advances the dispatch watermark even for an identical deadline.
func subscriptionProbeCurrent(a, observed *Auth, seq uint64) bool {
	if a == nil || a.RegistrationEpoch != observed.RegistrationEpoch || a.CredentialVersion != observed.CredentialVersion ||
		a.Provider != observed.Provider || a.cooldownRecordedSeq >= seq || CredentialsChanged(a, observed) {
		return false
	}
	for _, key := range []string{"account_id", "account_uuid", "organization_uuid", "organization_id", "org_id"} {
		if authMetadataString(a, key) != authMetadataString(observed, key) {
			return false
		}
	}
	if a.Generation == observed.Generation {
		return true
	}
	if !cooldownQuotaEqual(a.Quota, observed.Quota) || !cooldownErrorEqual(a.LastError, observed.LastError) ||
		!maps.Equal(a.Quota.cooldownSignals, observed.Quota.cooldownSignals) {
		return false
	}
	for model, state := range a.ModelStates {
		if state == nil || !state.Quota.Exceeded {
			continue
		}
		before := observed.ModelStates[model]
		if state.cooldownRecordedSeq >= seq || before == nil || !cooldownQuotaEqual(state.Quota, before.Quota) ||
			!cooldownErrorEqual(state.LastError, before.LastError) || !maps.Equal(state.Quota.cooldownSignals, before.Quota.cooldownSignals) {
			return false
		}
	}
	return true
}

// Only commit a fresh result for the same registration. A quota lookup is
// not an inference success and must not change request statistics or bindings.
func (m *Manager) applySubscriptionUsage(ctx context.Context, observed *Auth, usage ojson.Result, seq uint64) {
	unlock, err := m.lockAuthMutationContext(ctx, observed.ID)
	if err != nil {
		return
	}
	m.mu.Lock()
	a := m.auths[observed.ID]
	now := time.Now()
	if ctx.Err() != nil || m.HomeEnabled() || !subscriptionProbeCurrent(a, observed, seq) ||
		!needsSubscriptionUsage(a, now) || !releaseSubscriptionLimit(a, usage, now) {
		m.mu.Unlock()
		unlock()
		return
	}
	m.trackAutoRefreshLocked()
	defer m.finishAutoRefreshInFlight()
	a.Metadata = maps.Clone(a.Metadata)
	delete(a.Metadata, subscriptionProofKey)
	a.subscriptionRecheckAfter = time.Time{}
	a.subscriptionReloadGeneration = 0
	a.Generation++
	a.UpdatedAt = now
	errPersist := m.persistLocked(context.WithoutCancel(ctx), a)
	snapshot := a.Clone()
	m.mu.Unlock()
	unlock()
	m.scheduler.upsertAuth(snapshot)
	if !m.applyAuthRegistryProjections(snapshot, now) {
		m.scheduleAuthRegistryProjectionResync(snapshot)
	}
	m.persistCooldownStates(context.Background())
	entry := log.WithField("provider", snapshot.Provider)
	if errPersist != nil {
		entry.Warn("failed to persist subscription quota recovery")
	}
	entry.Info("provider confirmed subscription quota recovery before scheduled reset")
}

func releaseSubscriptionLimit(a *Auth, usage ojson.Result, now time.Time) bool {
	provider := executorKeyFromAuth(a)
	if a.Quota.Reason == "credential_quota" && a.Quota.NextRecoverAt.After(now) {
		if !subscriptionAvailable(provider, usage, a.Quota) {
			return false
		}
		releaseCredentialQuota(a, a.Clone(), now, false)
		return true
	}
	released := false
	for _, state := range a.ModelStates {
		if recoverableSubscriptionModel(provider, state, now) && subscriptionAvailable(provider, usage, state.Quota) {
			resetModelState(state, now)
			released = true
		}
	}
	if released {
		applyCooldownFields(&a.Quota, QuotaState{})
		updateAggregatedAvailability(a, now)
		if !a.Unavailable && !hasModelError(a, now) {
			a.Status = StatusActive
			a.LastError = nil
			a.StatusMessage = ""
		}
	}
	return released
}
