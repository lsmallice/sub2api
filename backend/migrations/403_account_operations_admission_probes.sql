-- Account-operations-owned automatic admission. No procurement or notification
-- policy can grant success, change a probe fence, or clear this quarantine.
CREATE TABLE account_operations_admission_probes (
    account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    pause_token TEXT NOT NULL,
    model TEXT NOT NULL,
    identity_digest TEXT NOT NULL,
    evidence_epoch BIGINT NOT NULL,
    failure_version BIGINT NOT NULL,
    lease_owner TEXT NOT NULL,
    lease_fence BIGINT NOT NULL DEFAULT 1,
    lease_until TIMESTAMPTZ,
    started_at TIMESTAMPTZ NOT NULL,
    next_probe_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    attempts INTEGER NOT NULL DEFAULT 1,
    outcome TEXT NOT NULL DEFAULT 'pending',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX account_operations_admission_candidates
    ON accounts(id)
    WHERE deleted_at IS NULL
      AND extra->'account_operations_admission'->>'phase' = 'awaiting_verification';
