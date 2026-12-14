SET LOCAL lock_timeout = '2s';

-- Track the source and group behind the last quote for each monitored account.
ALTER TABLE upstream_monitor_state ADD COLUMN IF NOT EXISTS last_rate_scope text;
