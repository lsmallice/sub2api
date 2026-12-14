package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"math"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	NewAPIRateBindingKey = "newapi_rate_binding"
	newAPIChannelRate    = "newapi_channel"
	newAPIBoundRate      = "newapi_bound"
	newAPIPublicRate     = "newapi_public"
	newAPIRateInterval   = 5 * time.Minute
)

// An omitted binding means exact key lookup in the one matching managed site.
// An explicit token follows that token's group, even if the upstream renames it.
type NewAPIRateBinding struct {
	Source         string `json:"source"`
	ChannelID      int64  `json:"channel_id,omitempty"`
	TokenID        int64  `json:"token_id,omitempty"`
	Group          string `json:"group,omitempty"`
	NotifyIncrease bool   `json:"notify_increase,omitempty"`
	NotifyEmail    bool   `json:"notify_email,omitempty"`
}

// Reference prices never enter the token billing data used for cost and guards.
type NewAPIRateSnapshot struct {
	Source string   `json:"source,omitempty"`
	Group  string   `json:"group,omitempty"`
	Rate   *float64 `json:"rate,omitempty"`
	Error  string   `json:"error,omitempty"`
}

func validNewAPIRateGroup(group string) bool {
	return group != "" && strings.TrimSpace(group) == group && !strings.EqualFold(group, "auto") &&
		utf8.RuneCountInString(group) <= 128 && strings.IndexFunc(group, unicode.IsControl) < 0
}

func newAPIRateBinding(extra map[string]any) (NewAPIRateBinding, error) {
	var b NewAPIRateBinding
	raw := extra[NewAPIRateBindingKey]
	if raw == nil {
		return b, nil
	}
	data, err := json.Marshal(raw)
	if err == nil && len(data) <= 1024 && json.Unmarshal(data, &b) == nil {
		switch b.Source {
		case "auto":
			if b.ChannelID == 0 && b.TokenID == 0 && b.Group == "" {
				return b, nil
			}
		case "channel":
			if b.ChannelID > 0 && b.TokenID > 0 && b.Group == "" {
				return b, nil
			}
		case "public":
			if b.ChannelID == 0 && b.TokenID == 0 && validNewAPIRateGroup(b.Group) {
				return b, nil
			}
		}
	}
	return NewAPIRateBinding{}, infraerrors.BadRequest("INVALID_NEWAPI_RATE_BINDING", "Select an upstream channel and token or enter a fixed public pricing group")
}

func normalizeNewAPIRateBinding(extra map[string]any) error {
	b, err := newAPIRateBinding(extra)
	if err != nil {
		return err
	}
	if b.Source == "" {
		delete(extra, NewAPIRateBindingKey)
		return nil
	}
	if !b.NotifyIncrease {
		b.NotifyEmail = false
	}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	var normalized map[string]any
	if err := json.Unmarshal(data, &normalized); err != nil {
		return err
	}
	extra[NewAPIRateBindingKey] = normalized
	return nil
}

func NewAPIRateTargetChanged(before, after map[string]any) bool {
	old, errOld := newAPIRateBinding(before)
	next, errNext := newAPIRateBinding(after)
	return errOld != nil || errNext != nil || old.Group != next.Group || old.ChannelID != next.ChannelID || old.TokenID != next.TokenID
}

// A binding edit changes the quote, not the authenticated wallet. Keep the
// independent balance deadline and make the new rate due on the next cycle.
func NewAPIRateRebindSnapshot(before map[string]any) *UpstreamBillingProbeSnapshot {
	previous := decodeUpstreamBillingProbeSnapshot(before)
	if previous == nil || previous.UpstreamKind != UpstreamKindNewAPI {
		return nil
	}
	if previous.Balance != nil {
		previous.Balance.AssetWallet = ""
	}
	return &UpstreamBillingProbeSnapshot{
		Status: UpstreamBillingProbeStatusPending, UpstreamKind: UpstreamKindNewAPI,
		LastAttemptAt: previous.LastAttemptAt, Balance: previous.Balance,
	}
}

// Site matching is only for selecting a managed channel. Requests with its
// session always go to the channel's own vetted site URL, never the account URL.
func newAPIRateSite(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	return u.Scheme + "://" + host + ":" + effectiveUpstreamPort(u.Scheme, u.Port())
}

type newAPIRateToken struct {
	id      int64
	group   string
	keyHash [32]byte
}

type newAPIRateCatalog struct {
	rates    map[string]float64
	tokens   []newAPIRateToken
	owner    string
	observed time.Time
	problem  string
}

type newAPIRateCache struct {
	mu      sync.Mutex
	entries map[[32]byte]newAPIRateCatalog
}

func (c *newAPIRateCache) get(key [32]byte, now time.Time) (newAPIRateCatalog, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	return entry, ok && !entry.observed.After(now) && now.Before(entry.observed.Add(newAPIRateInterval))
}

func (c *newAPIRateCache) put(key [32]byte, entry newAPIRateCatalog) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[[32]byte]newAPIRateCatalog)
	}
	if len(c.entries) >= 128 {
		var oldest [32]byte
		var first time.Time
		for k, e := range c.entries {
			if first.IsZero() || e.observed.Before(first) {
				oldest, first = k, e.observed
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = entry
}

func (s *UpstreamBillingProbeService) cachedNewAPIRates(ctx context.Context, key [32]byte, load func(context.Context) newAPIRateCatalog) newAPIRateCatalog {
	result, _, _ := s.probeGroup.Do(fmt.Sprintf("newapi-rate:%x", key), func() (any, error) {
		now := s.currentTime().UTC()
		if cached, ok := s.newAPIRates.get(key, now); ok {
			return cached, nil
		}
		loadCtx, cancel := context.WithTimeout(ctx, upstreamBillingProbeRequestTimeout)
		defer cancel()
		entry := load(loadCtx)
		entry.observed = now
		if ctx.Err() == nil {
			s.newAPIRates.put(key, entry)
		}
		return entry, nil
	})
	return result.(newAPIRateCatalog)
}

func validNewAPIRate(value float64) bool {
	return value >= 0 && value < 1e12 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func (s *UpstreamBillingProbeService) publicNewAPIRates(ctx context.Context, account *Account, base string, target upstreamBillingProbeTarget) newAPIRateCatalog {
	endpoint := upstreamSiteRootURL(base, "/api/pricing")
	key := sha256.Sum256([]byte("public\x00" + endpoint + "\x00" + target.proxyURL))
	return s.cachedNewAPIRates(ctx, key, func(ctx context.Context) newAPIRateCatalog {
		public := upstreamBillingProbeTarget{proxyURL: target.proxyURL, skipHeaderOverrides: true}
		result := s.fetchUpstreamProbeBody(ctx, account, public, endpoint, 4<<20)
		var body struct {
			Success *bool               `json:"success"`
			Error   json.RawMessage     `json:"error"`
			Groups  map[string]*float64 `json:"group_ratio"`
		}
		if !upstreamProbeAnswered(result) || json.Unmarshal(result.body, &body) != nil || (body.Success != nil && !*body.Success) || len(body.Error) > 0 || len(body.Groups) == 0 || len(body.Groups) > 2048 {
			return newAPIRateCatalog{problem: "pricing_unavailable"}
		}
		rates := make(map[string]float64, len(body.Groups))
		for group, value := range body.Groups {
			if value != nil && validNewAPIRateGroup(group) && validNewAPIRate(*value) {
				rates[group] = *value
			}
		}
		return newAPIRateCatalog{rates: rates}
	})
}

func (s *UpstreamChannelService) rateChannel(ctx context.Context, base string, id int64) (*UpstreamChannel, string) {
	if s == nil || s.repo == nil || newAPIRateSite(base) == "" {
		return nil, "channel_required"
	}
	var channels []UpstreamChannel
	if id > 0 {
		channel, err := s.repo.GetUpstreamChannel(ctx, id)
		if err != nil || channel == nil {
			return nil, "channel_unavailable"
		}
		channels = []UpstreamChannel{*channel}
	} else {
		rows, total, err := s.repo.ListUpstreamChannels(ctx, UpstreamChannelFilter{SiteKind: UpstreamChannelSiteKindNewAPI, Status: UpstreamChannelStatusActive, Page: 1, PageSize: upstreamChannelMaxPageSize})
		if err != nil {
			return nil, "channel_unavailable"
		}
		if total > int64(len(rows)) {
			return nil, "channel_ambiguous"
		}
		channels = rows
	}
	var match *UpstreamChannel
	for i := range channels {
		c := &channels[i]
		if c.SiteKind != UpstreamChannelSiteKindNewAPI || c.Status != UpstreamChannelStatusActive || newAPIRateSite(c.SiteURL) != newAPIRateSite(base) {
			continue
		}
		if match != nil {
			return nil, "channel_ambiguous"
		}
		match = c
	}
	if match == nil {
		return nil, "channel_required"
	}
	return match, ""
}

// Do not retain plaintext tokens or match masked prefixes, names or prices.
func (s *UpstreamChannelService) readNewAPIRates(ctx context.Context, channel *UpstreamChannel) newAPIRateCatalog {
	failed := newAPIRateCatalog{problem: "channel_unavailable"}
	beforeURL, beforeKind := channel.SiteURL, channel.SiteKind
	proxy, err := s.checkProxyURL(ctx, channel.ProxyURL)
	if err != nil {
		return failed
	}
	session, err := s.session(ctx, channel)
	if err != nil || session == nil || channel.SiteURL != beforeURL || channel.SiteKind != beforeKind || channel.Status != UpstreamChannelStatusActive {
		return failed
	}
	groups, err := s.client.NewAPIAPIKeyGroups(ctx, channel.SiteURL, proxy, session)
	if err != nil || len(groups) > 2048 {
		return failed
	}
	catalog := newAPIRateCatalog{rates: make(map[string]float64), owner: upstreamAssetOwner(channel, session.UserID)}
	for _, g := range groups {
		if !validNewAPIRateGroup(g.Name) || g.RatioMissing || !validNewAPIRate(g.Ratio) {
			continue
		}
		if _, exists := catalog.rates[g.Name]; exists {
			return failed
		}
		catalog.rates[g.Name] = g.Ratio
	}
	if len(catalog.rates) == 0 {
		return newAPIRateCatalog{problem: "group_rate_missing"}
	}
	tokens, err := s.client.fetchAllNewAPITokens(ctx, channel.SiteURL, proxy, session)
	if err != nil || len(tokens) > newAPITokenMaxScanPages*newAPITokenListPageSize {
		return failed
	}
	for _, token := range tokens {
		if token.ID <= 0 || !validNewAPIRateGroup(token.Group) || (token.UserID > 0 && session.UserID > 0 && token.UserID != session.UserID) {
			continue
		}
		entry := newAPIRateToken{id: token.ID, group: token.Group}
		if !isMaskedNewAPIToken(token.Key) {
			entry.keyHash = sha256.Sum256([]byte(ensureNewAPITokenPrefix(token.Key)))
		}
		catalog.tokens = append(catalog.tokens, entry)
	}
	return catalog
}

func (c newAPIRateCatalog) quote(binding NewAPIRateBinding, apiKey string) NewAPIRateSnapshot {
	if c.problem != "" {
		return NewAPIRateSnapshot{Error: c.problem}
	}
	q := NewAPIRateSnapshot{Source: newAPIPublicRate, Group: binding.Group}
	if binding.Source != "public" {
		hash := sha256.Sum256([]byte(ensureNewAPITokenPrefix(apiKey)))
		var found bool
		for _, token := range c.tokens {
			if binding.TokenID > 0 {
				if token.id != binding.TokenID {
					continue
				}
				if token.keyHash != ([32]byte{}) && token.keyHash != hash {
					return NewAPIRateSnapshot{Error: "token_mismatch"}
				}
			} else if token.keyHash != hash {
				continue
			}
			if found {
				return NewAPIRateSnapshot{Error: "token_required"}
			}
			found = true
			q.Source, q.Group = newAPIChannelRate, token.group
			if token.keyHash != hash {
				q.Source = newAPIBoundRate
			}
		}
		if !found {
			return NewAPIRateSnapshot{Error: "token_required"}
		}
	}
	rate, ok := c.rates[q.Group]
	if !ok {
		q.Error = "group_rate_missing"
		return q
	}
	q.Rate = &rate
	return q
}

func (s *UpstreamBillingProbeService) newAPIRateCatalogFor(ctx context.Context, account *Account, target upstreamBillingProbeTarget, base string, binding NewAPIRateBinding) newAPIRateCatalog {
	if binding.Source == "public" {
		return s.publicNewAPIRates(ctx, account, base, target)
	}
	channels := s.rateChannels.Load()
	channel, problem := channels.rateChannel(ctx, base, binding.ChannelID)
	if problem != "" {
		return newAPIRateCatalog{problem: problem}
	}
	// Include the managed account and its revision. Different customers on the
	// same domain can have different group prices.
	key := sha256.Sum256([]byte(fmt.Sprintf("channel:%d:%d:%s", channel.ID, channel.UpdatedAt.UnixNano(), channel.SiteURL)))
	return s.cachedNewAPIRates(ctx, key, func(ctx context.Context) newAPIRateCatalog {
		return channels.readNewAPIRates(ctx, channel)
	})
}

func (s *UpstreamBillingProbeService) probeNewAPIRate(ctx context.Context, account *Account, target upstreamBillingProbeTarget, base string, now time.Time, previous, snapshot *UpstreamBillingProbeSnapshot, skipBalance bool) *float64 {
	// New API has no Sub2API billing endpoint. Its synthetic 404 is not a
	// failure of the group price or a reason to reschedule a wallet read.
	snapshot.HTTPStatus = 0
	if snapshot.Balance != nil && snapshot.Balance.Status == UpstreamBillingProbeStatusOK && snapshot.Balance.LastError == "" {
		snapshot.Status, snapshot.LastError, snapshot.FailureCount = UpstreamBillingProbeStatusOK, "", 0
		if skipBalance && snapshot.Balance.NextProbeAt != nil {
			snapshot.NextProbeAt = *snapshot.Balance.NextProbeAt
		}
	} else if snapshot.Balance != nil && (snapshot.Balance.HTTPStatus == 401 || snapshot.Balance.HTTPStatus == 403 || snapshot.Balance.HTTPStatus == 429) {
		// A rate wake must never shorten the upstream's auth/quota backoff.
		return nil
	}
	defer func() {
		if deadline := snapshot.RateNextProbeAt; deadline != nil && (snapshot.NextProbeAt.IsZero() || deadline.Before(snapshot.NextProbeAt)) {
			snapshot.NextProbeAt = *deadline
		}
	}()
	if previous != nil && previous.NewAPIRate != nil && upstreamProbeIsAutomated(ctx) && previous.RateNextProbeAt != nil && previous.RateNextProbeAt.After(now) {
		snapshot.RateNextProbeAt = previous.RateNextProbeAt
		snapshot.SyncedRateMultiplier = previous.SyncedRateMultiplier
		snapshot.RateSyncRejectedReason, snapshot.RateSyncRejectedValue, snapshot.RateSyncRejectedAt = previous.RateSyncRejectedReason, previous.RateSyncRejectedValue, previous.RateSyncRejectedAt
		return nil
	}
	binding, err := newAPIRateBinding(account.Extra)
	catalog := newAPIRateCatalog{problem: "invalid_binding"}
	if err == nil {
		catalog = s.newAPIRateCatalogFor(ctx, account, target, base, binding)
	}
	// A different blue/green slot may already have persisted a newer price.
	if previous != nil && previous.NewAPIRate != nil && previous.ReceivedAt != nil && !catalog.observed.IsZero() && catalog.observed.Before(*previous.ReceivedAt) {
		snapshot.RateNextProbeAt = probeTimePtr(now.Add(time.Minute))
		return nil
	}
	quote := catalog.quote(binding, target.apiKey)
	if snapshot.Balance != nil {
		// Explicit import or operator confirmation may link a masked key for
		// reporting, but never makes its quote eligible for sync or guards.
		if quote.Source == newAPIChannelRate || declaredNewAPIWallet(account, binding, quote) {
			snapshot.Balance.AssetWallet = upstreamAssetWallet(account, target, base, snapshot, catalog.owner)
		} else if quote.Error != "channel_unavailable" {
			snapshot.Balance.AssetWallet = ""
		}
	}
	snapshot.RateNextProbeAt = probeTimePtr(now.Add(newAPIRateInterval))
	snapshot.Data = nil
	if quote.Error != "" {
		// Keep the last observation for display only. Never refresh its timestamp
		// or use a failed lookup as a new cost, even if the balance is fresh.
		if previous != nil && previous.NewAPIRate != nil && previous.NewAPIRate.Rate != nil {
			quote.Rate, quote.Source, quote.Group = previous.NewAPIRate.Rate, previous.NewAPIRate.Source, previous.NewAPIRate.Group
		} else {
			snapshot.ReceivedAt, snapshot.FreshUntil = nil, nil
		}
		snapshot.NewAPIRate = &quote
		return nil
	}
	snapshot.NewAPIRate = &quote
	snapshot.ReceivedAt = probeTimePtr(catalog.observed)
	snapshot.FreshUntil = probeTimePtr(catalog.observed.Add(2 * newAPIRateInterval))
	snapshot.RateNextProbeAt = probeTimePtr(catalog.observed.Add(newAPIRateInterval))
	snapshot.Status, snapshot.LastError, snapshot.FailureCount = UpstreamBillingProbeStatusOK, "", 0
	if quote.Source != newAPIChannelRate {
		return nil
	}
	snapshot.Data = map[string]any{
		"object": "newapi.group_rate", "schema_version": 1, "billing_scope": "token",
		"group_rate_multiplier": *quote.Rate, "resolved_rate_multiplier": *quote.Rate,
		"peak_rate_enabled": false, "effective_rate_multiplier": *quote.Rate,
		"observed_at": catalog.observed.Format(time.RFC3339Nano),
	}
	confirmed, expected := upstreamBillingRateSyncConfirmAnomaly(ctx)
	return proposeUpstreamRateSync(account, snapshot, account.BillingRateMultiplier(), now, confirmed, expected)
}

// Notify only after the account CAS succeeds. A replay of the same quote,
// a new binding or a switch between public and private prices is not a rise.
func (s *UpstreamBillingProbeService) notifyNewAPIRateRise(ctx context.Context, account *Account, previous, current *UpstreamBillingProbeSnapshot) {
	if previous == nil || current == nil || previous.NewAPIRate == nil || current.NewAPIRate == nil || account.SubsiteID != nil || current.ReceivedAt == nil {
		return
	}
	old, next := previous.NewAPIRate, current.NewAPIRate
	if next.Error != "" || old.Rate == nil || next.Rate == nil || *next.Rate <= *old.Rate || old.Group != next.Group || old.Source != next.Source {
		return
	}
	binding, err := newAPIRateBinding(account.Extra)
	if err != nil || !binding.NotifyIncrease {
		return
	}
	label := "渠道报价"
	if next.Source == newAPIPublicRate {
		label = "公开参考价"
	}
	if next.Source == newAPIBoundRate {
		label = "绑定分组参考价"
	}
	title := fmt.Sprintf("上游倍率上涨 · #%d", account.ID)
	body := fmt.Sprintf("%s · %s · %s\n%.6gx → %.6gx", account.Name, next.Group, label, *old.Rate, *next.Rate)
	if *old.Rate > 0 {
		body += fmt.Sprintf("（+%.2f%%）", UpstreamRateChangePct(*old.Rate, *next.Rate))
	}
	key := fmt.Sprintf("upstream:rate-rise:%d:%d", account.ID, current.ReceivedAt.UnixNano())
	DefaultNotificationHub().Publish(ctx, NotificationMessage{EventKind: "upstream.alert", Target: NotificationTargetAdmins, DedupeKey: key, Title: title, Body: body, Group: "上游监控", Level: NotificationLevelWarning})
	if !binding.NotifyEmail {
		return
	}
	sender := s.getEmailSender()
	if sender == nil {
		return
	}
	ctx = WithoutSubsiteTenant(ctx)
	audience, ok := s.resolveUpstreamBalanceAlertAudience(ctx, account, UpstreamBalanceAlertConfig{NotifyEmail: true})
	if !ok {
		return
	}
	guard, cache := s.resolveAlertEmailRateGuard()
	for _, recipient := range audience.emailRecipients {
		if guard != nil {
			input := NotificationEmailSendInput{Event: NotificationEmailEventUpstreamBalanceAlert, RecipientEmail: recipient, SourceID: key}
			if allowed, _ := guard.Allow(ctx, cache, toEmailNotificationInput(input)); !allowed {
				continue
			}
		}
		if err := sender.SendEmail(ctx, recipient, title, "<p>"+html.EscapeString(body)+"</p>"); err != nil {
			slog.Warn("upstream_rate_alert_email_failed", "account_id", account.ID)
		}
	}
}
