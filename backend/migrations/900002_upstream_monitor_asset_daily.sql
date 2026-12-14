SET LOCAL lock_timeout = '2s';

-- Per-account history remains available for key diagnostics. The aggregate
-- history uses only opaque, tenant-scoped asset identifiers and observations.
CREATE TABLE IF NOT EXISTS upstream_monitor_asset_daily (
    day DATE NOT NULL,
    asset_id TEXT NOT NULL,
    unit VARCHAR(16) NOT NULL,
    balance_close NUMERIC(20,8) NOT NULL,
    observed_at TIMESTAMPTZ NOT NULL,
    spend NUMERIC(20,8) NOT NULL DEFAULT 0,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    PRIMARY KEY (asset_id, unit, day)
);
CREATE INDEX IF NOT EXISTS idx_upstream_monitor_asset_day ON upstream_monitor_asset_daily(day);
