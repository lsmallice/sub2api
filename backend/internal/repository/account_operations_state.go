package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

type operationsAccountState struct {
	a                      service.Account
	health                 service.AccountHealthSnapshot
	pausedAt               *time.Time
	overrideRevision       int64
	hasOverride            bool
	credentialsUnavailable bool
	evidenceEpoch          int64
}

func loadOperationsAccounts(ctx context.Context, tx *sql.Tx, groups []int64, all bool) ([]operationsAccountState, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.platform,a.type,a.status,a.schedulable,a.concurrency,a.expires_at,a.auto_pause_on_expired,a.extra,a.credentials,COALESCE(a.credentials_cipher,''),a.rate_limit_reset_at,a.overload_until,a.temp_unschedulable_until,a.proxy_id,p.protocol,p.host,p.status,ARRAY(SELECT group_id FROM account_groups WHERE account_id=a.id ORDER BY group_id),h.last_success_at,h.last_failure_at,h.pause_until,h.pause_token,h.paused_at,o.revision,COALESCE(h.evidence_epoch,0) FROM accounts a LEFT JOIN account_operations_health h ON h.account_id=a.id LEFT JOIN proxies p ON p.id=a.proxy_id AND p.deleted_at IS NULL LEFT JOIN account_operations_fallback_overrides o ON o.account_id=a.id WHERE a.deleted_at IS NULL AND a.parent_account_id IS NULL AND ($2 OR EXISTS(SELECT 1 FROM account_groups ag WHERE ag.account_id=a.id AND ag.group_id=ANY($1)) OR a.extra ? 'account_operations_fallback') ORDER BY a.id LIMIT 2001`, pq.Array(groups), all)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []operationsAccountState{}
	for rows.Next() {
		var v operationsAccountState
		var extra, credentials []byte
		var cipher string
		var groupIDs pq.Int64Array
		var protocol, host, status, token sql.NullString
		var rev sql.NullInt64
		if err = rows.Scan(&v.a.ID, &v.a.Platform, &v.a.Type, &v.a.Status, &v.a.Schedulable, &v.a.Concurrency, &v.a.ExpiresAt, &v.a.AutoPauseOnExpired, &extra, &credentials, &cipher, &v.a.RateLimitResetAt, &v.a.OverloadUntil, &v.a.TempUnschedulableUntil, &v.a.ProxyID, &protocol, &host, &status, &groupIDs, &v.health.LastSuccessAt, &v.health.LastFailureAt, &v.health.PauseUntil, &token, &v.pausedAt, &rev, &v.evidenceEpoch); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(extra, &v.a.Extra); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(credentials, &v.a.Credentials); err != nil {
			return nil, err
		}
		if v.a.Type == service.AccountTypeAPIKey && (cipher != "" || IsSealedCredentials(v.a.Credentials)) {
			v.a.Credentials, err = decodeCredentialsStored(credentials, cipher)
			if err != nil {
				v.credentialsUnavailable = true
				v.a.Credentials = nil
			}
		}
		v.a.GroupIDs = []int64(groupIDs)
		if v.a.ProxyID != nil {
			v.a.Proxy = &service.Proxy{ID: *v.a.ProxyID, Protocol: protocol.String, Host: host.String, Status: status.String}
		}
		v.health.AccountID = v.a.ID
		v.health.Platform = v.a.Platform
		v.health.GroupIDs = v.a.GroupIDs
		v.health.Concurrency = v.a.Concurrency
		v.health.LeaseUntil = v.a.ExpiresAt
		v.health.LeaseKnown = v.a.ExpiresAt != nil
		v.health.PauseToken = token.String
		if token.Valid {
			v.health.PauseOwner = "account_operations"
		}
		if admission, ok := v.a.Extra[service.AccountOperationsAdmissionKey].(map[string]any); ok {
			if t, ok := admission["token"].(string); ok {
				v.health.PauseToken = t
				v.health.PauseOwner = "delivery_admission"
			}
		}
		v.overrideRevision = rev.Int64
		v.hasOverride = rev.Valid
		out = append(out, v)
	}
	if len(out) > 2000 {
		return nil, errors.New("account operations scope exceeds 2000 accounts")
	}
	return out, rows.Err()
}

func operationsHealth(v operationsAccountState, now time.Time, freshness int, evidenceEpoch int64) string {
	if v.health.PauseToken != "" || service.HasAccountOperationsPause(&v.a) {
		return "paused"
	}
	if !v.a.IsSchedulable() || v.a.ProxyID != nil && (v.a.Proxy == nil || v.a.Proxy.Status != service.StatusActive) {
		return "paused"
	}
	if v.evidenceEpoch != evidenceEpoch {
		return "unknown"
	}
	if v.health.LastFailureAt != nil && (v.health.LastSuccessAt == nil || !v.health.LastSuccessAt.After(*v.health.LastFailureAt)) {
		if now.Sub(*v.health.LastFailureAt) > time.Duration(freshness)*time.Second {
			return "unknown"
		}
		return "unhealthy"
	}
	if v.health.LastSuccessAt == nil || now.Sub(*v.health.LastSuccessAt) > time.Duration(freshness)*time.Second {
		return "unknown"
	}
	return "healthy"
}

func (r *accountOperationsRepository) Snapshot(ctx context.Context, groups []int64) (service.AccountOperationsSnapshot, error) {
	now := time.Now().UTC()
	out := service.AccountOperationsSnapshot{ObservedAt: now, Accounts: []service.AccountHealthSnapshot{}, Fallback: []service.AccountFallbackDemand{}}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var raw []byte
	var c service.AccountOperationsConfig
	if err = tx.QueryRowContext(ctx, `SELECT config,evidence_epoch FROM account_operations_config WHERE id`).Scan(&raw, &c.EvidenceEpoch); err != nil {
		return out, err
	}
	if err = json.Unmarshal(raw, &c); err != nil {
		return out, err
	}
	accounts, err := loadOperationsAccounts(ctx, tx, groups, len(groups) == 0)
	if err != nil {
		return out, err
	}
	out.Revision = c.Revision
	out.Known = true
	out.FreshUntil = now.Add(5 * time.Second)
	for _, v := range accounts {
		if v.a.Type != service.AccountTypeOAuth {
			continue
		}
		if len(groups) > 0 {
			match := false
			for _, g := range groups {
				if slices.Contains(v.a.GroupIDs, g) {
					match = true
				}
			}
			if !match {
				continue
			}
		}
		v.health.Health = operationsHealth(v, now, c.FreshnessSeconds, c.EvidenceEpoch)
		// Quota headroom is advisory for admission but authoritative for the
		// purchasing forecast, which drops nearly exhausted accounts from the
		// reserve instead of buying replacements for them.
		if pct, ok := service.OpenAIQuotaHeadroomPercent(v.a.Extra, now); ok {
			v.health.QuotaHeadroomPercent = &pct
		}
		if v.health.Health == "unknown" {
			out.Known = false
			if v.evidenceEpoch != c.EvidenceEpoch {
				out.Degraded = true
			}
		}
		out.Accounts = append(out.Accounts, v.health)
	}
	rows, err := tx.QueryContext(ctx, `SELECT group_id,account_id,state,reason,updated_at FROM account_operations_fallback_demands WHERE ($1 OR group_id=ANY($2)) ORDER BY group_id`, len(groups) == 0, pq.Array(groups))
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var d service.AccountFallbackDemand
		if err = rows.Scan(&d.GroupID, &d.AccountID, &d.State, &d.Reason, &d.UpdatedAt); err != nil {
			rows.Close()
			return out, err
		}
		out.Fallback = append(out.Fallback, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	return out, tx.Commit()
}

func (r *accountOperationsRepository) reconcileTx(ctx context.Context, tx *sql.Tx, c service.AccountOperationsConfig, now time.Time) ([]int64, error) {
	groups := []int64{}
	for _, t := range c.RequestFallback.Targets {
		groups = append(groups, t.GroupID)
	}
	accounts, err := loadOperationsAccounts(ctx, tx, groups, false)
	if err != nil {
		return nil, err
	}
	byID := map[int64]*operationsAccountState{}
	for i := range accounts {
		byID[accounts[i].a.ID] = &accounts[i]
	}
	// Re-read every account we may change under deterministic locks. No network
	// calls are allowed until commit and scheduler cache publication.
	if err = lockOperationsTransitionAccounts(ctx, tx, c); err != nil {
		return nil, err
	}
	// Re-read after locks: a manual scheduling write may have won the race.
	accounts, err = loadOperationsAccounts(ctx, tx, groups, false)
	if err != nil {
		return nil, err
	}
	byID = map[int64]*operationsAccountState{}
	for i := range accounts {
		byID[accounts[i].a.ID] = &accounts[i]
	}
	wanted := map[int64][]service.AccountRequestFallbackTarget{}
	activeGroups := []int64{}
	if c.RequestFallback.Enabled {
		for _, t := range c.RequestFallback.Targets {
			healthy, unknown := 0, 0
			for _, v := range accounts {
				if v.a.Type != service.AccountTypeOAuth || !slices.Contains(v.a.GroupIDs, t.GroupID) {
					continue
				}
				switch operationsHealth(v, now, c.FreshnessSeconds, c.EvidenceEpoch) {
				case "healthy":
					healthy++
				case "unknown":
					unknown++
				}
			}
			state, reason := "idle", "healthy_oauth_available"
			candidate := byID[t.AccountID]
			var previous string
			err = tx.QueryRowContext(ctx, `SELECT state FROM account_operations_fallback_demands WHERE group_id=$1 AND account_id=$2`, t.GroupID, t.AccountID).Scan(&previous)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			valid := fallbackCandidateValid(candidate, t, c.Revision)
			if healthy == 0 {
				if unknown > 0 {
					state, reason = "unknown", "oauth_evidence_missing"
					if previous == "active" && valid {
						state = "active"
						reason = "awaiting_verified_recovery"
					}
				} else if !valid {
					state, reason = "unavailable", "fallback_account_ineligible"
				} else {
					state, reason = "active", "no_healthy_oauth"
				}
			}
			if state == "active" {
				wanted[t.AccountID] = append(wanted[t.AccountID], t)
			}
			activeGroups = append(activeGroups, t.GroupID)
			res, err := tx.ExecContext(ctx, `INSERT INTO account_operations_fallback_demands(group_id,account_id,state,reason) VALUES($1,$2,$3,$4) ON CONFLICT(group_id) DO UPDATE SET account_id=EXCLUDED.account_id,state=EXCLUDED.state,reason=EXCLUDED.reason,updated_at=clock_timestamp() WHERE (account_operations_fallback_demands.account_id,account_operations_fallback_demands.state,account_operations_fallback_demands.reason) IS DISTINCT FROM (EXCLUDED.account_id,EXCLUDED.state,EXCLUDED.reason)`, t.GroupID, t.AccountID, state, reason)
			if err != nil {
				return nil, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return nil, err
			}
			if n > 0 {
				kind := "request_fallback_disabled"
				switch state {
				case "active":
					kind = "request_fallback_enabled"
				case "unknown":
					kind = "request_fallback_unknown"
				case "unavailable":
					kind = "request_fallback_unavailable"
				}
				if err = operationsEvent(ctx, tx, &t.AccountID, &t.GroupID, kind, reason); err != nil {
					return nil, err
				}
			}
		}
	}
	rows, err := tx.QueryContext(ctx, `DELETE FROM account_operations_fallback_demands WHERE NOT(group_id=ANY($1)) RETURNING account_id,group_id`, pq.Array(activeGroups))
	if err != nil {
		return nil, err
	}
	removed := [][2]int64{}
	for rows.Next() {
		var pair [2]int64
		if err = rows.Scan(&pair[0], &pair[1]); err != nil {
			rows.Close()
			return nil, err
		}
		removed = append(removed, pair)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, pair := range removed {
		if err = operationsEvent(ctx, tx, &pair[0], &pair[1], "request_fallback_disabled", "policy_disabled_or_removed"); err != nil {
			return nil, err
		}
	}
	changed := []int64{}
	for _, v := range accounts {
		if v.a.Type != service.AccountTypeAPIKey {
			continue
		}
		_, owned := v.a.Extra[service.AccountOperationsFallbackKey]
		scopes := wanted[v.a.ID]
		if len(scopes) > 0 && !owned && v.a.Schedulable {
			continue
		} // manual enablement
		if !owned && len(scopes) == 0 {
			continue
		}
		var result sql.Result
		marker, _ := v.a.Extra[service.AccountOperationsFallbackKey].(map[string]any)
		if marker["owner"] == "external" {
			if scopes == nil {
				scopes = []service.AccountRequestFallbackTarget{}
			}
			raw, _ := json.Marshal(map[string]any{"owner": "external", "scopes": scopes})
			result, err = tx.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(COALESCE(extra,'{}'),'{account_operations_fallback}',$2::jsonb),updated_at=clock_timestamp() WHERE id=$1 AND extra->'account_operations_fallback' IS DISTINCT FROM $2::jsonb`, v.a.ID, string(raw))
		} else if len(scopes) == 0 {
			result, err = tx.ExecContext(ctx, `UPDATE accounts SET schedulable=false,extra=extra-'account_operations_fallback',updated_at=clock_timestamp() WHERE id=$1 AND extra ? 'account_operations_fallback'`, v.a.ID)
		} else {
			raw, _ := json.Marshal(map[string]any{"owner": "account_operations", "scopes": scopes})
			result, err = tx.ExecContext(ctx, `UPDATE accounts SET schedulable=true,extra=jsonb_set(COALESCE(extra,'{}'),'{account_operations_fallback}',$2::jsonb),updated_at=clock_timestamp() WHERE id=$1 AND (NOT schedulable OR extra->'account_operations_fallback' IS DISTINCT FROM $2::jsonb)`, v.a.ID, string(raw))
		}
		if err != nil {
			return nil, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return nil, err
		}
		if n > 0 {
			changed = append(changed, v.a.ID)
			if err = enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountChanged, &v.a.ID, nil, nil); err != nil {
				return nil, err
			}
		}
	}
	return changed, nil
}

func fallbackCandidateValid(v *operationsAccountState, t service.AccountRequestFallbackTarget, revision int64) bool {
	if v == nil || v.credentialsUnavailable || v.a.Type != service.AccountTypeAPIKey || !slices.Contains(v.a.GroupIDs, t.GroupID) {
		return false
	}
	if v.hasOverride && !v.a.Schedulable {
		return false
	}
	if v.health.LastFailureAt != nil && (v.health.LastSuccessAt == nil || !v.health.LastSuccessAt.After(*v.health.LastFailureAt)) {
		return false
	}
	a := v.a
	a.Schedulable = true
	if !a.IsSchedulable() || a.ProxyID != nil && (a.Proxy == nil || a.Proxy.Status != service.StatusActive) {
		return false
	}
	if key, ok := a.Credentials["api_key"].(string); (!ok || key == "") && !IsSealedCredentials(a.Credentials) {
		return false
	}
	for _, model := range t.Models {
		if !a.IsModelSupported(model) {
			return false
		}
	}
	for _, protocol := range t.Protocols {
		if protocol == "messages" && a.Platform != service.PlatformAnthropic {
			return false
		}
		if protocol != "messages" && a.Platform != service.PlatformOpenAI {
			return false
		}
		if protocol == "chat_completions" && !a.SupportsOpenAIEndpointCapability(service.OpenAIEndpointCapabilityChatCompletions) {
			return false
		}
	}
	return true
}

func (r *accountOperationsRepository) Recover(ctx context.Context, id int64, request service.AccountOperationsRecovery) error {
	tx, c, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockOperationsTransitionAccounts(ctx, tx, c, id); err != nil {
		return err
	}
	if !request.Confirm || request.PauseToken == "" {
		return service.ErrAccountOperationsInvalid
	}
	var extra []byte
	var manual bool
	var status string
	var success, failure, paused, until, verifiedStarted *time.Time
	var verifiedEpoch int64
	var token sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT a.extra,a.schedulable,a.status,h.verified_at,h.last_failure_at,h.paused_at,h.pause_until,h.pause_token,COALESCE(h.verified_epoch,0),h.verified_started_at FROM accounts a LEFT JOIN account_operations_health h ON h.account_id=a.id WHERE a.id=$1 AND a.deleted_at IS NULL FOR UPDATE OF a`, id).Scan(&extra, &manual, &status, &success, &failure, &paused, &until, &token, &verifiedEpoch, &verifiedStarted)
	if err != nil {
		return err
	}
	var values map[string]any
	if err = json.Unmarshal(extra, &values); err != nil {
		return err
	}
	admission := false
	if marker, ok := values[service.AccountOperationsAdmissionKey].(map[string]any); ok && marker["token"] == request.PauseToken {
		if marker["phase"] == "awaiting_egress" {
			return service.ErrAccountOperationsInvalid
		}
		admission = true
		token.String = request.PauseToken
		token.Valid = true
		if at, ok := marker["created_at"].(string); ok {
			parsed, e := time.Parse(time.RFC3339Nano, at)
			if e != nil {
				return service.ErrAccountOperationsInvalid
			}
			paused = &parsed
		}
	}
	now := time.Now().UTC()
	if !token.Valid || token.String != request.PauseToken {
		return service.ErrAccountOperationsConflict
	}
	if !manual || status != service.StatusActive || success == nil || paused == nil || verifiedStarted == nil || !verifiedStarted.After(*paused) || !success.After(*paused) || now.Sub(*success) > time.Duration(c.FreshnessSeconds)*time.Second || failure != nil && !success.After(*failure) || until != nil && now.Before(*until) || verifiedEpoch != c.EvidenceEpoch {
		return service.ErrAccountOperationsInvalid
	}
	key := service.AccountOperationsPauseKey
	if admission {
		key = service.AccountOperationsAdmissionKey
	}
	if _, err = tx.ExecContext(ctx, `UPDATE accounts SET extra=extra-$2,updated_at=clock_timestamp() WHERE id=$1`, id, key); err != nil {
		return err
	}
	if !admission {
		if _, err = tx.ExecContext(ctx, `UPDATE account_operations_health SET pause_token=NULL,paused_at=NULL,pause_until=NULL,rule_id=NULL WHERE account_id=$1`, id); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM account_operations_counters WHERE account_id=$1`, id); err != nil {
		return err
	}
	ids, err := r.reconcileTx(ctx, tx, c, now)
	if err != nil {
		return err
	}
	if err = enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		return err
	}
	if err = operationsEvent(ctx, tx, &id, nil, "health_recovered", "verified_terminal_success"); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.publish(ctx, append(ids, id))
	return nil
}
