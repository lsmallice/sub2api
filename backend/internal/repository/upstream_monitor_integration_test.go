//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Account deletion is soft. Isolate both generations of daily rows on a reused
// integration database so one run never imports another run's cutover spend.
func monitorTestUnit(t *testing.T) string {
	t.Helper()
	unit := "T" + uuid.NewString()[:13]
	t.Cleanup(func() {
		for _, table := range []string{"upstream_monitor_daily", "upstream_monitor_asset_daily"} {
			_, err := integrationDB.ExecContext(context.Background(), `DELETE FROM `+table+` WHERE unit=$1`, unit)
			require.NoError(t, err)
		}
	})
	return unit
}

func TestUpstreamMonitorWalletRollups(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	repo := NewUpstreamMonitorRepository(integrationDB)
	monitor := service.NewUpstreamMonitorService(repo)
	unit := monitorTestUnit(t)
	create := func(key, wallet string, amount float64, minutes int) int64 {
		t.Helper()
		account := mustCreateAccount(t, integrationEntClient, &service.Account{
			Name: "asset-" + key,
			Extra: map[string]any{"upstream_billing_probe": map[string]any{
				"upstream_kind": "newapi", "status": "ok",
				"balance": map[string]any{"status": "ok", "asset_key": key, "asset_wallet": wallet,
					"received_at": now.Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339Nano),
					"data":        map[string]any{"unit": unit, "wallet_balance": amount, "wallet_status": "available", "remaining": 2.0}},
			}},
		})
		t.Cleanup(func() {
			_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", account.ID)
			require.NoError(t, err)
		})
		return account.ID
	}
	update := func(id int64, amount float64, minutes int) {
		t.Helper()
		_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(jsonb_set(extra,
			'{upstream_billing_probe,balance,data,wallet_balance}',to_jsonb($2::numeric)),
			'{upstream_billing_probe,balance,received_at}',to_jsonb($3::text)) WHERE id=$1`, id, amount,
			now.Add(time.Duration(minutes)*time.Minute).Format(time.RFC3339Nano))
		require.NoError(t, err)
	}
	a := create("A", "shared", 120, 1)
	b := create("B", "shared", 100, 3)
	create("C", "independent", 100, 2)
	create("D", "", 100, 1)
	create("D", "", 100, 2) // exact key, unlinked: count the finite quota once
	check := func(total, spend float64) {
		t.Helper()
		overview, err := monitor.Overview(ctx)
		require.NoError(t, err)
		require.Contains(t, overview.Currencies, service.UpstreamCurrencyTotal{Unit: unit, Total: total, Accounts: 5, Sources: 3, Unlinked: 1})
		require.Contains(t, overview.Spend, service.UpstreamSpendTotal{Unit: unit, Today: spend, Last7Days: spend, Last30Days: spend, WalletSince: service.UpstreamBeijingDay(time.Now())})
		trend, err := monitor.Trend(ctx, 7)
		require.NoError(t, err)
		for _, point := range trend {
			if point.Unit == unit {
				require.Equal(t, total, *point.BalanceClose)
				require.Equal(t, spend, point.Spend)
				require.EqualValues(t, 3, point.Accounts)
				return
			}
		}
		t.Fatal("missing asset trend")
	}
	sample := func() {
		t.Helper()
		_, err := monitor.SampleNow(ctx)
		require.NoError(t, err)
	}
	sample()
	check(202, 0)
	update(a, 95, 4)
	sample()
	check(197, 5)
	update(b, 97, 3) // delayed sibling must not reverse the previous drop
	sample()
	check(197, 5)
	update(b, 110, 5) // top-up
	sample()
	update(a, 105, 6)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			_, err := service.NewUpstreamMonitorService(repo).SampleNow(ctx)
			errs <- err
		}()
	}
	for i := 0; i < 2; i++ {
		require.NoError(t, <-errs, fmt.Sprintf("sampler %d", i))
	}
	check(207, 10)
	for _, id := range []int64{a, b} {
		points, err := monitor.History(ctx, id, now)
		require.NoError(t, err)
		require.Len(t, points, 1)
		require.Equal(t, 2.0, points[0].Balance, "account detail retains its key quota")
	}
}

func TestUpstreamMonitorWalletCutover(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	day := service.UpstreamBeijingDay(now)
	unit := monitorTestUnit(t)
	a := mustCreateAccount(t, integrationEntClient, &service.Account{
		Name: "wallet-cutover", Extra: map[string]any{"upstream_billing_probe": map[string]any{
			"upstream_kind": "sub2api", "status": "ok",
			"balance": map[string]any{"status": "ok", "received_at": now.UTC().Format(time.RFC3339Nano), "asset_wallet": "first",
				"data": map[string]any{"unit": unit, "remaining": 100}},
		}},
	})
	t.Cleanup(func() {
		_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", a.ID)
		require.NoError(t, err)
	})
	_, err := integrationDB.ExecContext(ctx, `INSERT INTO upstream_monitor_daily(day, account_id, unit, spend, balance_close)
		VALUES ($1::date - 1, $2, $3, 7, 150), ($1::date, $2, $3, 13, 113)`, day, a.ID, unit)
	require.NoError(t, err)
	monitor := service.NewUpstreamMonitorService(NewUpstreamMonitorRepository(integrationDB))
	_, err = monitor.SampleNow(ctx)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE upstream_monitor_daily SET spend=99 WHERE day=$1::date AND account_id=$2`, day, a.ID)
	require.NoError(t, err)
	_, err = monitor.SampleNow(ctx)
	require.NoError(t, err)
	overview, err := monitor.Overview(ctx)
	require.NoError(t, err)
	require.Contains(t, overview.Spend, service.UpstreamSpendTotal{Unit: unit, Today: 13, Last7Days: 20, Last30Days: 20, WalletSince: day})
	trend, err := monitor.Trend(ctx, 7)
	require.NoError(t, err)
	for _, p := range trend {
		if p.Unit == unit && p.Day == day {
			require.Equal(t, 100.0, *p.BalanceClose)
			require.EqualValues(t, 1, p.Accounts)
			return
		}
	}
	t.Fatal("missing cutover trend")
}

func TestUpstreamMonitorOverviewExecutesAllQueries(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	failedAccount := mustCreateAccount(t, integrationEntClient, &service.Account{
		Name: "000-upstream-overview",
		Extra: map[string]any{
			"upstream_billing_rate_sync_enabled": true,
			"upstream_billing_probe": map[string]any{
				"status": "ok", "upstream_kind": "sub2api", "received_at": now.Format(time.RFC3339), "synced_rate_multiplier": 0.7,
				"data": map[string]any{"effective_rate_multiplier": 0.75},
				"balance": map[string]any{
					"status": "failed", "received_at": now.Format(time.RFC3339), "last_error": "unavailable",
					"data": map[string]any{"remaining": 7.25, "unit": "MONITOR"},
				},
			},
		},
	})
	t.Cleanup(func() {
		_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", failedAccount.ID)
		require.NoError(t, err)
	})
	healthyAccount := mustCreateAccount(t, integrationEntClient, &service.Account{
		Name: "001-upstream-overview-ok",
		Extra: map[string]any{
			"upstream_billing_probe": map[string]any{
				"status": "ok", "upstream_kind": "newapi", "received_at": now.Format(time.RFC3339),
				"balance": map[string]any{
					"status": "ok", "received_at": now.Format(time.RFC3339),
					"data": map[string]any{"unlimited": true, "wallet_balance": 12.5, "wallet_status": "available", "unit": "MONITOR"},
				},
			},
		},
	})
	t.Cleanup(func() {
		_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", healthyAccount.ID)
		require.NoError(t, err)
	})
	pendingAccount := mustCreateAccount(t, integrationEntClient, &service.Account{
		Name: "002-upstream-overview-pending",
		Extra: map[string]any{
			"upstream_billing_probe": map[string]any{
				"status": "ok", "upstream_kind": "sub2api", "received_at": now.Format(time.RFC3339),
				"balance": map[string]any{
					"status": "pending", "received_at": now.Format(time.RFC3339),
					"data": map[string]any{"remaining": 99.0, "unit": "MONITOR"},
				},
			},
		},
	})
	t.Cleanup(func() {
		_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", pendingAccount.ID)
		require.NoError(t, err)
	})
	newAPIFiniteAndWallet := mustCreateAccount(t, integrationEntClient, &service.Account{
		Name: "003-upstream-overview-newapi-wallet",
		Extra: map[string]any{
			"upstream_billing_probe": map[string]any{
				"status": "ok", "upstream_kind": "newapi", "received_at": now.Format(time.RFC3339),
				"balance": map[string]any{
					"status": "ok", "received_at": now.Format(time.RFC3339),
					"data": map[string]any{"remaining": 3.0, "wallet_balance": 19.5, "wallet_status": "available", "unit": "MONITOR"},
				},
			},
		},
	})
	t.Cleanup(func() {
		_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", newAPIFiniteAndWallet.ID)
		require.NoError(t, err)
	})
	repo := NewUpstreamMonitorRepository(integrationDB)
	overview, err := repo.Overview(ctx, now)
	require.NoError(t, err, "the real PostgreSQL parser must accept every overview query")
	require.GreaterOrEqual(t, overview.TotalAccounts, int64(4))
	require.GreaterOrEqual(t, overview.Failed, int64(1))
	require.GreaterOrEqual(t, overview.Pending, int64(1))
	currencyFound := false
	for _, currency := range overview.Currencies {
		if currency.Unit == "MONITOR" {
			currencyFound = true
			require.Equal(t, 15.5, currency.Total, "failed and pending snapshots must be excluded while unlimited New API wallet (12.5) and finite key remaining (3.0) are summed")
			require.EqualValues(t, 2, currency.Accounts)
		}
	}
	require.True(t, currencyFound)
	found := false
	for _, item := range overview.Attention {
		if item.AccountID == failedAccount.ID {
			found = true
			require.Equal(t, "sub2api", item.UpstreamKind)
			require.Equal(t, 7.25, *item.Balance)
			require.Equal(t, 0.75, *item.Rate)
			require.Equal(t, 0.7, *item.RateSynced)
			require.True(t, item.RateSyncEnabled, "attention rows must retain the explicit SELECT/Scan order")
		}
	}
	require.True(t, found)
}

func TestUpstreamMonitorNewAPIRateHistory(t *testing.T) {
	ctx := context.Background()
	account := mustCreateAccount(t, integrationEntClient, &service.Account{Name: "newapi-rate-reference"})
	t.Cleanup(func() {
		_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", account.ID)
		require.NoError(t, err)
	})
	repo := NewUpstreamMonitorRepository(integrationDB)
	monitor := service.NewUpstreamMonitorService(repo)
	observe := func(group string, rate float64, reason string) {
		t.Helper()
		_, err := integrationDB.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_build_object('upstream_billing_probe',jsonb_build_object(
			'upstream_kind','newapi','status','ok', 'newapi_rate', jsonb_strip_nulls(jsonb_build_object(
			'source','newapi_public','group',$2::text,'rate',$3::numeric,'error',NULLIF($4::text,''))))) WHERE id=$1`, account.ID, group, rate, reason)
		require.NoError(t, err)
		_, err = monitor.SampleNow(ctx)
		require.NoError(t, err)
	}
	observe("A", 0.05, "")
	observe("A", 0.08, "")
	observe("B", 0.2, "")
	observe("B", 0.2, "pricing_unavailable")
	changes, count, err := monitor.RateChanges(ctx, service.UpstreamRateFilter{AccountID: account.ID})
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	require.Equal(t, "newapi_public", changes[0].Source)
	require.InDelta(t, 60.0, changes[0].ChangePct, 1e-6)
	rows, _, err := monitor.List(ctx, service.UpstreamMonitorFilter{Search: account.Name})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "B", rows[0].RateGroup)
	require.Equal(t, "failed", rows[0].RateStatus)
	require.Equal(t, 0.2, *rows[0].Rate)
}

func TestUpstreamMonitorConcurrentRateChange(t *testing.T) {
	ctx := context.Background()
	a := mustCreateAccount(t, integrationEntClient, &service.Account{Name: "asset-rate-race"})
	t.Cleanup(func() {
		_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", a.ID)
		require.NoError(t, err)
	})
	repo := NewUpstreamMonitorRepository(integrationDB)
	old := 0.1
	batch := []service.UpstreamSampleWrite{{AccountID: a.ID, Rate: old, HasRate: true, RateScope: "scope", RateSource: "newapi_channel"}}
	apply := func() error {
		cutoff := time.Now().AddDate(-1, 0, 0)
		return repo.ApplySamples(ctx, batch, cutoff, cutoff, cutoff)
	}
	require.NoError(t, apply())
	batch[0].PreviousRate, batch[0].Rate, batch[0].RateChanged = &old, 0.15, true
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- apply() }()
	}
	require.NoError(t, <-results)
	require.NoError(t, <-results)
	changes, total, err := service.NewUpstreamMonitorService(repo).RateChanges(ctx, service.UpstreamRateFilter{AccountID: a.ID})
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Equal(t, old, changes[0].OldRate)
	require.Equal(t, 0.15, changes[0].NewRate)
}

func TestUpstreamMonitorRateChangesFractionalPercentage(t *testing.T) {
	ctx := context.Background()
	account := mustCreateAccount(t, integrationEntClient, &service.Account{Name: "upstream-fractional-rate"})
	t.Cleanup(func() {
		_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", account.ID)
		require.NoError(t, err)
	})
	now := time.Now().UTC().Truncate(time.Microsecond)
	_, err := integrationDB.ExecContext(ctx, `
INSERT INTO upstream_rate_changes(account_id, old_rate, new_rate, changed_at)
VALUES ($1, 1, 1.006, $2), ($1, 1, 1.004, $2)`, account.ID, now)
	require.NoError(t, err)
	repo := NewUpstreamMonitorRepository(integrationDB)
	for _, step := range []struct {
		minPct float64
		total  int64
	}{{0, 2}, {0.5, 1}, {0.7, 0}} {
		items, total, err := repo.RateChanges(ctx, service.UpstreamRateFilter{
			AccountID: account.ID, From: now.Add(-time.Minute), MinPct: step.minPct, Page: 1, PageSize: 20,
		})
		require.NoError(t, err)
		require.Equal(t, step.total, total)
		require.Len(t, items, int(step.total))
	}
}

func TestUpstreamMonitorRecordAlertsCooldown(t *testing.T) {
	for _, kind := range []string{service.UpstreamAlertKindBalanceLow, service.UpstreamAlertKindRateJump} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			account := mustCreateAccount(t, integrationEntClient, &service.Account{Name: "upstream-alert-" + kind})
			t.Cleanup(func() {
				_, err := softDeleteAccounts(ctx, integrationEntClient, "id = $1", account.ID)
				require.NoError(t, err)
			})
			repo := NewUpstreamMonitorRepository(integrationDB)
			now := time.Now().UTC().Truncate(time.Microsecond)
			balance, threshold, oldRate, newRate := 5.0, 10.0, 1.0, 1.5
			alert := service.UpstreamAlert{
				AccountID: account.ID,
				Kind:      kind,
				Level:     "warning",
				Balance:   &balance,
				Threshold: &threshold,
				Unit:      "USD",
				OldRate:   &oldRate,
				NewRate:   &newRate,
				Message:   "Upstream monitor test alert",
				CreatedAt: now,
			}
			for _, step := range []struct {
				after    time.Duration
				recorded int
				total    int64
			}{
				{after: 0, recorded: 1, total: 1},
				{after: time.Minute, recorded: 0, total: 1},
				{after: 7 * time.Hour, recorded: 1, total: 2},
			} {
				alert.CreatedAt = now.Add(step.after)
				recorded, err := repo.RecordAlerts(ctx, []service.UpstreamAlert{alert}, alert.CreatedAt.Add(-6*time.Hour))
				require.NoError(t, err)
				require.Len(t, recorded, step.recorded)

				items, total, err := repo.Alerts(ctx, service.UpstreamAlertFilter{
					AccountID: account.ID, Kind: kind, From: now.Add(-time.Second), Page: 1, PageSize: 10,
				})
				require.NoError(t, err)
				require.Equal(t, step.total, total)
				require.Len(t, items, int(step.total))
				require.Equal(t, kind, items[0].Kind)
				require.Equal(t, alert.Level, items[0].Level)
				require.Equal(t, alert.Balance, items[0].Balance)
				require.Equal(t, alert.Threshold, items[0].Threshold)
				require.Equal(t, alert.Unit, items[0].Unit)
				require.Equal(t, alert.OldRate, items[0].OldRate)
				require.Equal(t, alert.NewRate, items[0].NewRate)
				require.Equal(t, alert.Message, items[0].Message)
			}
		})
	}
}
