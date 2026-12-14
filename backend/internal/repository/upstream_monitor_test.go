package repository

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Check the SQL sent by every CTE consumer, not just an isolated SQL fragment.
func TestUpstreamMonitorQueriesHaveDefinedUniqueColumns(t *testing.T) {
	var queries []string
	matcher := sqlmock.QueryMatcherFunc(func(_, actual string) error {
		queries = append(queries, actual)
		return nil
	})
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	repo := NewUpstreamMonitorRepository(db)
	now := time.Now().UTC().Truncate(time.Second)
	accountRow := func() *sqlmock.Rows {
		return sqlmock.NewRows([]string{
			"id", "name", "notes", "platform", "type", "status", "upstream_kind",
			"balance_text", "wallet_balance_text", "wallet_status", "unit_assumed_text", "unit", "unlimited_text", "balance_status", "balance_received_at", "balance_fresh_until", "balance_error",
			"rate_text", "rate_status", "rate_received_at", "rate_error", "rate_synced_text", "rate_sync_text",
			"last_sample_at", "threshold", "enabled", "balance_json", "rate_source", "rate_group", "rate_fresh_until",
			"wallet_linked", "notify_increase", "account_balance_alert",
		}).AddRow(7, "monitor", "notes", "openai", "apikey", "active", "newapi",
			"7.25", "19.6", "available", "true", "USD", "false", "failed", now.Format(time.RFC3339), now.Format(time.RFC3339), "unavailable",
			"0.75", "ok", now.Format(time.RFC3339), "", "0.7", "true", now, 10.0, true, `{"status":"failed","data":{"plan_name":"my-key"}}`, "newapi_channel", "vip", now.Add(time.Hour).Format(time.RFC3339), true, true, false)
	}
	mock.ExpectQuery("overview").WillReturnRows(sqlmock.NewRows([]string{"total", "balance", "healthy", "pending", "failed", "unsupported", "stale", "rate"}).AddRow(1, 0, 0, 0, 1, 0, 0, 1))
	mock.ExpectQuery("currencies").WillReturnRows(sqlmock.NewRows([]string{"unit", "total", "accounts", "sources", "unlinked"}).AddRow("USD", 8.5, 3, 2, 1))
	mock.ExpectQuery("attention").WillReturnRows(accountRow())
	mock.ExpectQuery("rate count").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectQuery("last sample").WillReturnRows(sqlmock.NewRows([]string{"sampled_at"}).AddRow(now))
	mock.ExpectQuery("list count").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery("list").WillReturnRows(accountRow())
	mock.ExpectQuery("export").WillReturnRows(accountRow())

	overview, err := repo.Overview(context.Background(), now)
	require.NoError(t, err)
	items, total, err := repo.ListAccounts(context.Background(), service.UpstreamMonitorFilter{Page: 1, PageSize: 20})
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	exported, err := repo.ListAccountsForExport(context.Background(), service.UpstreamMonitorFilter{}, 10)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, queries, 8)
	require.Len(t, overview.Attention, 1)
	require.Equal(t, items, overview.Attention)
	require.Equal(t, items, exported)
	require.Equal(t, "notes", items[0].Notes)
	require.Equal(t, "newapi", items[0].UpstreamKind)
	require.Equal(t, 7.25, *items[0].Balance)
	require.NotNil(t, items[0].WalletBalance)
	require.Equal(t, 19.6, *items[0].WalletBalance)
	require.Equal(t, "available", items[0].WalletStatus)
	require.True(t, items[0].UnitAssumed)
	require.NotNil(t, items[0].Usage)
	require.Equal(t, "my-key", items[0].Usage.PlanName)
	require.Equal(t, 0.75, *items[0].Rate)
	require.Equal(t, "newapi_channel", items[0].RateSource)
	require.Equal(t, "vip", items[0].RateGroup)
	require.Equal(t, now.Add(time.Hour), *items[0].RateFreshTo)
	require.Equal(t, 0.7, *items[0].RateSynced)
	require.True(t, items[0].RateSyncEnabled)
	require.True(t, items[0].WalletLinked)
	require.True(t, items[0].NotifyIncrease)
	require.False(t, items[0].AccountBalanceAlert)
	require.Equal(t, now, *items[0].LastSampledAt)
	require.Equal(t, 10.0, *items[0].AlertThreshold)
	require.True(t, items[0].AlertEnabled)

	require.Equal(t, []service.UpstreamCurrencyTotal{{Unit: "USD", Total: 8.5, Accounts: 3, Sources: 2, Unlinked: 1}}, overview.Currencies)
	require.Contains(t, queries[0], "NOT IN ('', 'failed', 'unsupported', 'pending')")
	require.Contains(t, queries[1], "DISTINCT ON (asset_id, unit)")
	require.Contains(t, queries[1], "b->>'status' IN ('ok','stale')")
	require.NotContains(t, queries[1], "credentials")

	shaped := regexp.MustCompile(`(?s)shaped AS \(\s*SELECT (.*?)\s+FROM (src|accounts)\b`)
	alias := regexp.MustCompile(`\bAS ([a-z_]+)$`)
	bare := regexp.MustCompile(`^[a-z_]+$`)
	expected := strings.Fields(`id name notes platform type status rate_sync_text upstream_kind balance_text wallet_balance_text wallet_status unit_assumed_text unit unlimited_text balance_status balance_received_at balance_fresh_until balance_error rate_text rate_status rate_received_at rate_error rate_synced_text balance_json rate_source rate_group rate_fresh_until notify_increase account_balance_alert`)
	checked := 0
	for _, query := range queries {
		if !strings.Contains(query, "shaped AS (") {
			continue
		}
		checked++
		match := shaped.FindStringSubmatch(query)
		require.Len(t, match, 3, "full query must include shaped CTE: %s", query)
		seen := map[string]bool{}
		// These projections have no commas in identifiers or aliases. Function
		// argument fragments cannot match either a bare identifier or an alias.
		for _, part := range strings.Split(match[1], ",") {
			part = strings.TrimSpace(part)
			var name string
			if output := alias.FindStringSubmatch(part); output != nil {
				name = output[1]
			} else if bare.MatchString(part) {
				name = part
				if match[2] == "accounts" {
					require.Contains(t, strings.Fields("id name platform type status"), name, "accounts has no bare column %s", name)
				} else {
					require.Contains(t, strings.Fields("id name notes platform type status rate_sync_text notify_increase account_balance_alert"), name)
				}
			} else {
				continue
			}
			require.False(t, seen[name], "duplicate output %s in full query: %s", name, query)
			seen[name] = true
		}
		require.Len(t, seen, len(expected))
		for _, name := range expected {
			require.True(t, seen[name], "missing CTE output %s", name)
		}
		for _, ref := range regexp.MustCompile(`\bv\.([a-z_]+)`).FindAllStringSubmatch(query, -1) {
			require.True(t, seen[ref[1]] || ref[1] == "balance_num" || ref[1] == "wallet_balance_num" || ref[1] == "effective_balance_num", "undefined projected column %s", ref[1])
		}
	}
	require.Equal(t, 5, checked, "overview, attention, list count, list and export must be checked")
}

func TestUpstreamMonitorListProbeSnapshotsExcludesFailedAndUsesWalletFallback(t *testing.T) {
	var captured string
	matcher := sqlmock.QueryMatcherFunc(func(_, actual string) error {
		captured = actual
		return nil
	})
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectQuery("snapshots").WillReturnRows(sqlmock.NewRows([]string{
		"id", "balance_status", "balance_text", "balance_scope", "unit", "rate_text", "balance_json", "rate_source", "rate_scope", "notify_increase",
	}).AddRow(11, "ok", "209.88", "wallet", "USD", "", `{"status":"ok","data":{"plan_name":"默认令牌"}}`, "newapi_public", "test-scope", true))

	items, err := NewUpstreamMonitorRepository(db).ListProbeSnapshots(context.Background())
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, items, 1)
	require.Equal(t, "ok", items[0].BalanceStatus)
	require.Equal(t, "209.88", items[0].BalanceText)
	require.Equal(t, "wallet", items[0].BalanceScope)
	require.Equal(t, "test-scope", items[0].RateScope)
	require.Equal(t, "newapi_public", items[0].RateSource)
	require.True(t, items[0].NotifyIncrease)
	require.Contains(t, captured, "NOT IN ('', 'failed', 'unsupported', 'pending')")
	require.Contains(t, captured, "wallet_balance")
	require.Contains(t, captured, "'wallet'")
}

func TestUpstreamMonitorRateChangesAcceptsFractionalPercentage(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	filter := service.UpstreamRateFilter{From: time.Now().UTC().Add(-time.Hour), AccountID: 7, MinPct: 0.5, Page: 1, PageSize: 20}
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM upstream_rate_changes[\s\S]+\$3::numeric = 0`).
		WithArgs(filter.From, filter.AccountID, filter.MinPct).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectQuery(`SELECT c.id,[\s\S]+\$3::numeric = 0`).
		WithArgs(filter.From, filter.AccountID, filter.MinPct, filter.PageSize, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "name", "old_rate", "new_rate", "changed_at", "source"}).
			AddRow(1, 7, "monitor", 1.0, 1.005, time.Now().UTC(), "newapi_public"))
	items, total, err := NewUpstreamMonitorRepository(db).RateChanges(context.Background(), filter)
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, items, 1)
	require.InDelta(t, 0.5, items[0].ChangePct, 0.000001)
	require.Equal(t, "newapi_public", items[0].Source)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUpstreamMonitorRecordAlertsUsesExplicitParameterTypes(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	now := time.Date(2026, time.November, 17, 0, 0, 0, 0, time.UTC)
	alert := service.UpstreamAlert{
		AccountID: 7,
		Kind:      service.UpstreamAlertKindBalanceLow,
		Level:     "warning",
		Unit:      "USD",
		Message:   "Low balance",
		CreatedAt: now,
	}
	cooldownSince := now.Add(-6 * time.Hour)
	mock.ExpectBegin()
	mock.ExpectExec(upstreamAlertLockSQL).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`
INSERT INTO upstream_monitor_alerts(account_id, kind, level, balance, threshold, unit, old_rate, new_rate, message, created_at)
SELECT $1::bigint, $2::varchar, $3, $4, $5, $6, $7, $8, $9, $10
WHERE NOT EXISTS (
  SELECT 1 FROM upstream_monitor_alerts
  WHERE account_id = $1::bigint AND kind = $2::varchar AND created_at >= $11::timestamptz
)`).WithArgs(alert.AccountID, alert.Kind, alert.Level, nil, nil, alert.Unit, nil, nil,
		alert.Message, alert.CreatedAt, cooldownSince).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	recorded, err := NewUpstreamMonitorRepository(db).RecordAlerts(context.Background(), []service.UpstreamAlert{alert}, cooldownSince)
	require.NoError(t, err)
	require.Equal(t, []service.UpstreamAlert{alert}, recorded)
	require.NoError(t, mock.ExpectationsWereMet())
}
