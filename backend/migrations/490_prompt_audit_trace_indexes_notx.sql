CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_prompt_audit_events_client_request_id
    ON prompt_audit_events (client_request_id) WHERE client_request_id <> '';

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_prompt_audit_events_downstream_request_id
    ON prompt_audit_events (downstream_request_id) WHERE downstream_request_id <> '';
