-- Preserve both directions of X-Client-Request-ID. Older slots may keep
-- writing the previous column list during a blue/green rollout.
ALTER TABLE content_moderation_logs
    ADD COLUMN IF NOT EXISTS client_request_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS downstream_request_id VARCHAR(64) NOT NULL DEFAULT '';

ALTER TABLE prompt_audit_jobs
    ADD COLUMN IF NOT EXISTS client_request_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS downstream_request_id VARCHAR(64) NOT NULL DEFAULT '';

ALTER TABLE prompt_audit_events
    ADD COLUMN IF NOT EXISTS client_request_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS downstream_request_id VARCHAR(64) NOT NULL DEFAULT '';
