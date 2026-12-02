-- Independent, default-off account health and request fallback. No procurement state.
CREATE TABLE account_operations_config (
 id BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK(id),
 revision BIGINT NOT NULL DEFAULT 0,
 evidence_epoch BIGINT NOT NULL DEFAULT 0,
 config JSONB NOT NULL DEFAULT '{"revision":0,"observation_enabled":false,"health_enabled":false,"freshness_seconds":300,"rules":[],"request_fallback":{"enabled":false,"targets":[]}}',
 updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 reconciled_at TIMESTAMPTZ, degraded_at TIMESTAMPTZ
);
INSERT INTO account_operations_config(id) VALUES(TRUE);
CREATE TABLE account_operations_health (
 account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
 last_success_at TIMESTAMPTZ, last_failure_at TIMESTAMPTZ,
 verified_at TIMESTAMPTZ, verified_started_at TIMESTAMPTZ,
 evidence_epoch BIGINT NOT NULL DEFAULT 0, verified_epoch BIGINT NOT NULL DEFAULT 0,
 failure_version BIGINT NOT NULL DEFAULT 0,
 counter_epoch_started_at TIMESTAMPTZ,
 pause_token TEXT, paused_at TIMESTAMPTZ, pause_until TIMESTAMPTZ,
 rule_id TEXT, revision BIGINT NOT NULL DEFAULT 0
);
CREATE TABLE account_operations_outcomes (
 account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
 attempt_id TEXT NOT NULL,
 completed_at TIMESTAMPTZ NOT NULL, success BOOLEAN NOT NULL,
 error_class TEXT NOT NULL, revision BIGINT NOT NULL,
 PRIMARY KEY(account_id,attempt_id)
);
CREATE INDEX account_operations_outcomes_time ON account_operations_outcomes(completed_at);
CREATE TABLE account_operations_counters (
 account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
 rule_id TEXT NOT NULL, revision BIGINT NOT NULL,
 consecutive INTEGER NOT NULL DEFAULT 0, failures TIMESTAMPTZ[] NOT NULL DEFAULT '{}',
 PRIMARY KEY(account_id,rule_id)
);
CREATE TABLE account_operations_fallback_demands (
 group_id BIGINT PRIMARY KEY REFERENCES groups(id) ON DELETE CASCADE,
 account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
 state TEXT NOT NULL, reason TEXT NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE account_operations_fallback_overrides (
 account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
 revision BIGINT NOT NULL, enabled BOOLEAN NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE account_operations_events (
 id BIGSERIAL PRIMARY KEY,
 account_id BIGINT, group_id BIGINT,
 kind TEXT NOT NULL, reason TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX account_operations_events_time ON account_operations_events(created_at);
CREATE TABLE account_operations_admission_snapshots (
 id TEXT PRIMARY KEY, order_id TEXT NOT NULL UNIQUE, snapshot JSONB NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE account_operations_deliveries (
 order_id TEXT NOT NULL, supplier_id TEXT NOT NULL, identity_hash TEXT NOT NULL,
 supplier_order_id TEXT NOT NULL, snapshot_id TEXT NOT NULL REFERENCES account_operations_admission_snapshots(id),
 version BIGINT NOT NULL, credential_digest TEXT NOT NULL,
 account_id BIGINT REFERENCES accounts(id), state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 PRIMARY KEY(order_id,supplier_id,identity_hash), UNIQUE(supplier_id,identity_hash)
);

-- Domain markers survive stale generic account updates. Only the operations
-- repository sets this transaction-local flag. Other owners keep their fields.
CREATE FUNCTION account_operations_preserve_markers() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF current_setting('sub2api.account_operations_write',true) IS DISTINCT FROM 'on' THEN
  NEW.extra := COALESCE(NEW.extra,'{}'::jsonb) - 'account_operations_pause' - 'account_operations_fallback' - 'account_operations_admission';
  IF OLD.extra ? 'account_operations_pause' THEN NEW.extra := NEW.extra || jsonb_build_object('account_operations_pause',OLD.extra->'account_operations_pause'); END IF;
  IF OLD.extra ? 'account_operations_fallback' THEN NEW.extra := NEW.extra || jsonb_build_object('account_operations_fallback',OLD.extra->'account_operations_fallback'); END IF;
  IF OLD.extra ? 'account_operations_admission' THEN NEW.extra := NEW.extra || jsonb_build_object('account_operations_admission',OLD.extra->'account_operations_admission'); END IF;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER account_operations_a_preserve BEFORE UPDATE OF extra ON accounts
 FOR EACH ROW EXECUTE FUNCTION account_operations_preserve_markers();

-- Same-value full-row saves retain ownership. Explicit manual scheduling carries
-- the account ID through the existing accounttimer.ManualIntent transaction.
CREATE FUNCTION account_operations_manual_fallback() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE rev BIGINT; manual BOOLEAN;
BEGIN
 manual := OLD.id::text=ANY(string_to_array(COALESCE(current_setting('sub2api.account_operations_manual_accounts',true),''),','));
 IF current_setting('sub2api.account_operations_write',true) IS DISTINCT FROM 'on' AND OLD.type='apikey'
 AND (NEW.schedulable IS DISTINCT FROM OLD.schedulable OR manual) THEN
  SELECT revision INTO rev FROM account_operations_config WHERE id AND EXISTS (
   SELECT 1 FROM jsonb_array_elements(config->'request_fallback'->'targets') t WHERE (t->>'account_id')::bigint=OLD.id
  );
  IF rev IS NOT NULL OR OLD.extra ? 'account_operations_fallback' THEN
   INSERT INTO account_operations_fallback_overrides(account_id,revision,enabled)
    VALUES(OLD.id,COALESCE(rev,0),NEW.schedulable)
    ON CONFLICT(account_id) DO UPDATE SET revision=EXCLUDED.revision,enabled=EXCLUDED.enabled,updated_at=NOW();
   IF manual THEN
    NEW.extra := COALESCE(NEW.extra,'{}'::jsonb)-'account_operations_fallback';
   ELSIF OLD.extra ? 'account_operations_fallback' THEN
    NEW.extra := jsonb_set(COALESCE(NEW.extra,'{}'::jsonb),'{account_operations_fallback}',
      jsonb_set(OLD.extra->'account_operations_fallback','{owner}','"external"'::jsonb));
   END IF;
   INSERT INTO account_operations_events(account_id,kind,reason) VALUES(OLD.id,'fallback_ownership_released','external_scheduling_write');
  END IF;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER account_operations_z_manual BEFORE UPDATE OF schedulable ON accounts
 FOR EACH ROW EXECUTE FUNCTION account_operations_manual_fallback();
