package repository

import (
	"context"
	"database/sql"
)

// One definition for the live total and the daily series. Old snapshots have
// only a per-key route proof. A domain, token name or equal balance is never a
// wallet identifier. If a linked sibling has the exact same key, use its owner
// only when every known attribution for that key agrees.
var upstreamMonitorAssetsCTE = `
WITH observations AS (
  SELECT id, COALESCE(subsite_id::text, 'main') AS tenant,
         extra #>> '{upstream_billing_probe,upstream_kind}' AS kind,
         extra #> '{upstream_billing_probe,balance}' AS b
  FROM accounts WHERE deleted_at IS NULL AND extra ? 'upstream_billing_probe'
), amounts AS (
  SELECT id, tenant, kind,
    COALESCE(NULLIF(b->>'asset_key',''), NULLIF(b #>> '{data,wallet_route_identity}',''), 'account:' || id) AS key_id,
    NULLIF(b->>'asset_wallet','') AS owner_id,
    COALESCE(NULLIF(b #>> '{data,unit}',''), b #>> '{data,wallet_unit}', '') AS unit,
    (` + ollamaCloudUsageParseRFC3339SQL("(b->>'received_at')") + `)::timestamptz AS observed_at,
    CASE WHEN b #>> '{data,remaining}' ~ '^-?[0-9]+(\.[0-9]+)?$' THEN (b #>> '{data,remaining}')::numeric END AS remaining,
    CASE WHEN b #>> '{data,wallet_balance}' ~ '^-?[0-9]+(\.[0-9]+)?$'
      AND COALESCE(b #>> '{data,wallet_status}', '') <> 'forbidden'
      THEN (b #>> '{data,wallet_balance}')::numeric END AS wallet,
    kind = 'sub2api' AND COALESCE(b #>> '{data,mode}', '') <> 'quota_limited'
      AND NOT ((b->'data') ?| ARRAY['windows','quota_limit','quota_used']) AS wallet_mode
  FROM observations WHERE b->>'status' IN ('ok','stale')
), attributed AS (
  SELECT *, CASE WHEN MIN(owner_id) OVER k = MAX(owner_id) OVER k THEN MIN(owner_id) OVER k END AS owner
  FROM amounts WHERE remaining IS NOT NULL OR wallet IS NOT NULL
  WINDOW k AS (PARTITION BY tenant, kind, key_id, unit)
), classified AS (
  SELECT *, owner IS NOT NULL AND BOOL_OR(wallet IS NOT NULL OR wallet_mode) OVER
    (PARTITION BY tenant, kind, owner, unit) AS shared
  FROM attributed
), scoped AS (
  SELECT id, unit, observed_at, owner,
    tenant || ':' || COALESCE(kind,'') || CASE WHEN shared THEN ':wallet:' || owner ELSE ':key:' || key_id END AS asset_id,
    CASE WHEN shared THEN COALESCE(wallet, CASE WHEN wallet_mode THEN remaining END)
         ELSE COALESCE(remaining, wallet) END AS amount
  FROM classified
), assets AS (
  SELECT DISTINCT ON (asset_id, unit) asset_id, unit, amount, observed_at, owner,
    COUNT(*) OVER (PARTITION BY asset_id, unit) AS accounts
  FROM scoped
  ORDER BY asset_id, unit, (amount IS NOT NULL) DESC, observed_at DESC NULLS LAST, id DESC
)`

// Serialize just the local rollup, including manual samples on another slot.
// A disappearing or lagging key cannot move the observed balance backwards.
func sampleUpstreamAssets(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('upstream_monitor_asset_daily'))`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, upstreamMonitorAssetsCTE+`, today AS (
  SELECT (statement_timestamp() AT TIME ZONE 'Asia/Shanghai')::date AS day
), carry AS (
  -- At a mid-day cutover freeze the legacy estimate once. It has no wallet
  -- attribution and must never contribute another closing balance.
  INSERT INTO upstream_monitor_asset_daily (day, asset_id, unit, balance_close, observed_at, spend, active)
  SELECT d.day, 'legacy', d.unit, 0, statement_timestamp(), SUM(d.spend), false
  FROM upstream_monitor_daily d JOIN today ON d.day=today.day
  WHERE NOT EXISTS (SELECT 1 FROM upstream_monitor_asset_daily w WHERE w.unit=d.unit)
    AND EXISTS (SELECT 1 FROM assets a WHERE a.unit=d.unit AND a.observed_at IS NOT NULL AND a.amount IS NOT NULL)
  GROUP BY d.day, d.unit HAVING SUM(d.spend) > 0
  ON CONFLICT DO NOTHING
), retired AS (
  UPDATE upstream_monitor_asset_daily d SET active = false FROM today
  WHERE d.day = today.day AND d.active AND NOT EXISTS (
    SELECT 1 FROM assets a WHERE a.asset_id = d.asset_id AND a.unit = d.unit
  )
)
INSERT INTO upstream_monitor_asset_daily AS d (day, asset_id, unit, balance_close, observed_at, spend)
SELECT today.day, a.asset_id, a.unit,
  CASE WHEN prev.observed_at >= a.observed_at THEN prev.balance_close ELSE a.amount END,
  GREATEST(prev.observed_at, a.observed_at),
  CASE WHEN prev.observed_at < a.observed_at THEN GREATEST(prev.balance_close - a.amount, 0) ELSE 0 END
FROM assets a CROSS JOIN today
LEFT JOIN LATERAL (
  SELECT observed_at, balance_close FROM upstream_monitor_asset_daily
  WHERE asset_id = a.asset_id AND unit = a.unit AND day < today.day
  ORDER BY day DESC LIMIT 1
) prev ON true
WHERE a.observed_at IS NOT NULL AND a.amount IS NOT NULL
ON CONFLICT (asset_id, unit, day) DO UPDATE SET
  spend = d.spend + CASE WHEN EXCLUDED.observed_at > d.observed_at THEN GREATEST(d.balance_close - EXCLUDED.balance_close, 0) ELSE 0 END,
  balance_close = CASE WHEN EXCLUDED.observed_at > d.observed_at THEN EXCLUDED.balance_close ELSE d.balance_close END,
  observed_at = GREATEST(d.observed_at, EXCLUDED.observed_at), active = true
WHERE NOT d.active OR EXCLUDED.observed_at > d.observed_at`)
	return err
}

// Earlier days have no immutable wallet identity. Keep those estimates intact
// and never sum the old and new rollups for the same currency and day.
const upstreamMonitorDailyCTE = `
WITH daily AS (
  SELECT day, unit, spend, CASE WHEN active THEN balance_close END AS balance_close, true AS wallet_sample
  FROM upstream_monitor_asset_daily
  UNION ALL
  SELECT d.day, d.unit, d.spend, d.balance_close, false FROM upstream_monitor_daily d
  WHERE NOT EXISTS (SELECT 1 FROM upstream_monitor_asset_daily w WHERE w.day=d.day AND w.unit=d.unit)
)`
