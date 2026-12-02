package service

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

type accountOperationsProtocolKey struct{}

func WithAccountOperationsProtocol(ctx context.Context, protocol string) context.Context {
	return context.WithValue(ctx, accountOperationsProtocolKey{}, protocol)
}
func AccountOperationsRequestEligible(ctx context.Context, a *Account, model string) bool {
	if a == nil {
		return false
	}
	if _, managed := a.Extra[AccountOperationsFallbackKey]; !managed {
		return true
	}
	group := LocalQualityGroupFromContext(ctx)
	if g, ok := ctx.Value(ctxkey.Group).(*Group); ok && g != nil {
		group = &g.ID
	}
	protocol, _ := ctx.Value(accountOperationsProtocolKey{}).(string)
	if protocol == "" || model == "" {
		return false
	}
	return AccountOperationsFallbackEligible(a, group, model, protocol)
}

func DefaultAccountOperationsConfig() AccountOperationsConfig {
	return AccountOperationsConfig{FreshnessSeconds: 300, Rules: []AccountHealthRule{}, RequestFallback: AccountRequestFallbackConfig{Targets: []AccountRequestFallbackTarget{}}}
}

func ValidateAccountOperationsConfig(c AccountOperationsConfig) error {
	if c.Revision < 0 || c.FreshnessSeconds < 30 || c.FreshnessSeconds > 86400 || len(c.Rules) > 100 || len(c.RequestFallback.Targets) > 100 {
		return ErrAccountOperationsInvalid
	}
	seen := map[string]bool{}
	for _, r := range c.Rules {
		if r.ID == "" || len(r.ID) > 80 || strings.ContainsAny(r.ID, "\r\n\t") || seen[r.ID] || !slices.Contains([]string{"consecutive", "window"}, r.Mode) || r.Threshold < 1 || r.Threshold > 1000 || r.WindowSeconds < 1 || r.WindowSeconds > 86400 || r.CooldownSeconds < 1 || r.CooldownSeconds > 604800 || validateAutomationGroups(r.GroupIDs, true) != nil || len(r.ErrorClasses)+len(r.ErrorCodes)+len(r.HTTPStatuses) == 0 || len(r.ErrorClasses) > 4 || len(r.ErrorCodes) > 32 || len(r.HTTPStatuses) > 32 {
			return ErrAccountOperationsInvalid
		}
		seen[r.ID] = true
		for _, class := range r.ErrorClasses {
			if !IsAccountHealthError(class) {
				return ErrAccountOperationsInvalid
			}
		}
		for _, code := range r.ErrorCodes {
			if AccountHealthErrorCode(code) == "" {
				return ErrAccountOperationsInvalid
			}
		}
		for _, status := range r.HTTPStatuses {
			if status < 400 || status > 599 || status == 499 {
				return ErrAccountOperationsInvalid
			}
		}
	}
	groups := map[int64]bool{}
	for _, t := range c.RequestFallback.Targets {
		if t.GroupID <= 0 || t.AccountID <= 0 || groups[t.GroupID] || len(t.Models) == 0 || len(t.Models) > 100 || len(t.Protocols) == 0 || len(t.Protocols) > 3 {
			return ErrAccountOperationsInvalid
		}
		groups[t.GroupID] = true
		for _, m := range t.Models {
			if strings.TrimSpace(m) == "" || len(m) > 200 || strings.ContainsAny(m, "\r\n\t") || m == "*" {
				return ErrAccountOperationsInvalid
			}
		}
		for _, p := range t.Protocols {
			if !slices.Contains([]string{"responses", "chat_completions"}, p) {
				return ErrAccountOperationsInvalid
			}
		}
	}
	return nil
}

func IsAccountHealthError(class string) bool {
	return slices.Contains([]string{"account_auth", "account_rate_limit", "account_upstream", "account_transport"}, class)
}

// Identifier-only metadata keeps credentials, prompts and arbitrary messages
// out of the observation queue. No raw error payload is persisted by operations.
func AccountHealthErrorCode(code string) string {
	if len(code) < 1 || len(code) > 80 {
		return ""
	}
	for _, c := range code {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return ""
		}
	}
	return strings.ToLower(code)
}

func AccountHealthOutcomeExcluded(e AccountOperationsOutcome) bool {
	return e.StatusCode == 499 || slices.Contains([]string{"canceled", "local_capacity", "request_content", "probe_failed"}, e.ErrorClass)
}

// Alternatives are OR-ed within a rule. Explicit client/content attribution
// always wins over custom status/code matching.
func AccountHealthRuleMatches(r AccountHealthRule, e AccountOperationsOutcome) bool {
	if !e.Terminal || e.Success || AccountHealthOutcomeExcluded(e) {
		return false
	}
	if slices.Contains(r.ErrorClasses, e.ErrorClass) || slices.Contains(r.HTTPStatuses, e.StatusCode) {
		return true
	}
	code := AccountHealthErrorCode(e.ErrorCode)
	for _, configured := range r.ErrorCodes {
		if code != "" && code == AccountHealthErrorCode(configured) {
			return true
		}
	}
	return false
}

// Shared by HTTP, SSE and native upstream WS. Explicit credential codes must
// precede generic invalid-request classification, including an upstream 400.
func AccountHealthProtocolErrorClass(status int, code, errorType, terminal string) string {
	if status == 499 || terminal == "response.cancelled" || terminal == "response.canceled" {
		return "canceled"
	}
	if terminal == "response.incomplete" {
		return "request_content"
	}
	value := AccountHealthErrorCode(code) + " " + AccountHealthErrorCode(errorType)
	switch {
	case strings.Contains(value, "invalid_api_key"), strings.Contains(value, "invalid_token"), strings.Contains(value, "authentication"), strings.Contains(value, "unauthenticated"), strings.Contains(value, "token_expired"), strings.Contains(value, "account_deactivated"):
		return "account_auth"
	case strings.Contains(value, "context"), strings.Contains(value, "content"), strings.Contains(value, "tool"), strings.Contains(value, "invalid_request"), strings.Contains(value, "max_output"), strings.Contains(value, "max_tokens"):
		return "request_content"
	case strings.Contains(value, "rate_limit"), strings.Contains(value, "quota_exceeded"), strings.Contains(value, "resource_exhausted"):
		return "account_rate_limit"
	case strings.Contains(value, "server_error"), strings.Contains(value, "overloaded"), strings.Contains(value, "internal_error"):
		return "account_upstream"
	}
	return AccountHealthErrorClass(status, false, false, false)
}

func AccountHealthErrorClass(status int, canceled, local, requestScoped bool) string {
	if canceled || status == 499 {
		return "canceled"
	}
	if local {
		return "local_capacity"
	}
	if requestScoped {
		return "request_content"
	}
	switch {
	case status == 401 || status == 403:
		return "account_auth"
	case status == 429:
		return "account_rate_limit"
	case status >= 500 && status <= 599:
		return "account_upstream"
	case status >= 400 && status < 500:
		return "request_content"
	default:
		return "unknown"
	}
}

type AccountHealthCounter struct {
	Consecutive int
	Failures    []time.Time
}

// Bounded by the threshold: a paused account does not need an unbounded history.
// Ignored outcomes neither reset the streak nor claim health recovery.
func AdvanceAccountHealthCounter(v AccountHealthCounter, r AccountHealthRule, e AccountOperationsOutcome) (AccountHealthCounter, bool) {
	cutoff := e.CompletedAt.Add(-time.Duration(r.WindowSeconds) * time.Second)
	kept := make([]time.Time, 0, len(v.Failures)+1)
	for _, at := range v.Failures {
		if !at.Before(cutoff) {
			kept = append(kept, at)
		}
	}
	v.Failures = kept
	if e.Terminal && e.Success {
		v.Consecutive = 0
	}
	if AccountHealthRuleMatches(r, e) {
		v.Consecutive++
		if v.Consecutive > r.Threshold {
			v.Consecutive = r.Threshold
		}
		v.Failures = append(v.Failures, e.CompletedAt)
		slices.SortFunc(v.Failures, func(a, b time.Time) int { return a.Compare(b) })
		if len(v.Failures) > r.Threshold {
			v.Failures = v.Failures[len(v.Failures)-r.Threshold:]
		}
		if r.Mode == "consecutive" {
			return v, v.Consecutive >= r.Threshold
		}
		return v, len(v.Failures) >= r.Threshold
	}
	return v, false
}

func HasAccountOperationsPause(a *Account) bool {
	if a == nil {
		return false
	}
	for _, key := range []string{AccountOperationsPauseKey, AccountOperationsAdmissionKey} {
		if value, ok := a.Extra[key].(map[string]any); ok && value["token"] != "" && value["token"] != nil {
			return true
		}
	}
	return false
}

func HasAccountOperationsPendingEgress(a *Account) bool {
	if a == nil {
		return false
	}
	marker, _ := a.Extra[AccountOperationsAdmissionKey].(map[string]any)
	return marker["phase"] == "awaiting_egress"
}

// Managed fallback is unusable without an explicit group, model and protocol.
// An ordinary manually-enabled API account has no marker and remains unchanged.
func AccountOperationsFallbackEligible(a *Account, groupID *int64, model, protocol string) bool {
	if a == nil {
		return false
	}
	v, managed := a.Extra[AccountOperationsFallbackKey]
	if !managed {
		return true
	}
	if groupID == nil || *groupID <= 0 {
		return false
	}
	owner, ok := v.(map[string]any)
	if !ok {
		return false
	}
	scopes, ok := owner["scopes"].([]any)
	if !ok {
		return false
	}
	for _, raw := range scopes {
		scope, ok := raw.(map[string]any)
		if !ok || int64(parseExtraFloat64(scope["group_id"])) != *groupID {
			continue
		}
		matches := func(value any, needle string) bool {
			items, ok := value.([]any)
			if !ok {
				return false
			}
			for _, item := range items {
				if item == needle {
					return true
				}
			}
			return false
		}
		if (model == "" || matches(scope["models"], model)) && (protocol == "" || matches(scope["protocols"], protocol)) {
			return true
		}
	}
	return false
}
