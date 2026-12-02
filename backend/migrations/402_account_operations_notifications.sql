-- Domain events are projected into the existing leased notification queue.
-- Projection and delivery switches never participate in account health actions.
ALTER TABLE account_operations_events ADD COLUMN notification_projected_at TIMESTAMPTZ;
CREATE INDEX account_operations_events_notification_pending ON account_operations_events(id)
 WHERE notification_projected_at IS NULL AND kind IN (
 'health_paused','health_recovered','request_fallback_enabled',
 'request_fallback_disabled','request_fallback_unavailable');

ALTER TABLE account_ops_threshold_events DROP CONSTRAINT account_ops_threshold_events_kind_check;
ALTER TABLE account_ops_threshold_events ADD CONSTRAINT account_ops_threshold_events_kind_check
 CHECK(kind IN ('balance_threshold','quota_threshold','health_paused','health_recovered',
 'request_fallback_enabled','request_fallback_disabled','request_fallback_unavailable'));
