-- Account supplier procurement beta. No policy is enabled by this migration.
-- Money is exact points, never floating point. Network calls never run inside
-- these transactions. Lock order: config -> wallet -> rule -> channel -> order.
CREATE TABLE IF NOT EXISTS account_procurement_config (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    purchasing_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    automation_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    revision BIGINT NOT NULL DEFAULT 1
);
INSERT INTO account_procurement_config(singleton) VALUES (TRUE) ON CONFLICT DO NOTHING;

-- Wallet keys are supplier origins, conservatively shared across channel
-- aliases and distinct customer API keys on that origin. The ceiling is a
-- lifetime budget; reservations and confirmed spending both consume it.
CREATE TABLE IF NOT EXISTS account_procurement_wallets (
    wallet_key TEXT PRIMARY KEY,
    budget_limit NUMERIC(24,8) NOT NULL DEFAULT 0 CHECK (budget_limit >= 0),
    reserved NUMERIC(24,8) NOT NULL DEFAULT 0 CHECK (reserved >= 0),
    spent NUMERIC(24,8) NOT NULL DEFAULT 0 CHECK (spent >= 0),
    available NUMERIC(24,8),
    observed_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS account_suppliers (
    id BIGSERIAL PRIMARY KEY,
    revision BIGINT NOT NULL DEFAULT 1,
    config JSONB NOT NULL,
    key_cipher TEXT NOT NULL DEFAULT '',
    proxy_cipher TEXT NOT NULL DEFAULT '',
    wallet_key TEXT NOT NULL REFERENCES account_procurement_wallets(wallet_key),
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    max_concurrency INTEGER NOT NULL DEFAULT 1 CHECK (max_concurrency BETWEEN 1 AND 4),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS account_procurement_rules (
    id BIGSERIAL PRIMARY KEY,
    revision BIGINT NOT NULL DEFAULT 1,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    config JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS account_procurement_orders (
    id UUID PRIMARY KEY,
    request_id UUID NOT NULL UNIQUE,
    rule_id BIGINT REFERENCES account_procurement_rules(id),
    rule_revision BIGINT NOT NULL DEFAULT 0,
    replacement_for UUID REFERENCES account_procurement_orders(id),
    channel_id BIGINT NOT NULL REFERENCES account_suppliers(id),
    wallet_key TEXT NOT NULL REFERENCES account_procurement_wallets(wallet_key),
    amount NUMERIC(24,8) NOT NULL CHECK (amount >= 0),
    snapshot JSONB NOT NULL,
    connection_cipher TEXT NOT NULL,
    progress JSONB NOT NULL DEFAULT '{}',
    supplier_order_id TEXT NOT NULL DEFAULT '',
    budget_state TEXT NOT NULL DEFAULT 'reserved' CHECK (budget_state IN ('reserved', 'spent', 'released')),
    demand_blocking BOOLEAN NOT NULL DEFAULT TRUE,
    unblocked_at TIMESTAMPTZ,
    admission_bound_at TIMESTAMPTZ,
    submission_started_at TIMESTAMPTZ,
    attempts INTEGER NOT NULL DEFAULT 0,
    next_poll_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    poll_stopped BOOLEAN NOT NULL DEFAULT FALSE,
    lease_owner TEXT NOT NULL DEFAULT '',
    lease_fence BIGINT NOT NULL DEFAULT 0,
    lease_until TIMESTAMPTZ,
    spent_at TIMESTAMPTZ,
    admitted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (submission_started_at IS NULL OR admission_bound_at IS NOT NULL)
);
CREATE UNIQUE INDEX IF NOT EXISTS account_procurement_remote_unique
    ON account_procurement_orders(channel_id, supplier_order_id) WHERE supplier_order_id <> '';
CREATE UNIQUE INDEX IF NOT EXISTS account_procurement_replacement_unique
    ON account_procurement_orders(replacement_for) WHERE replacement_for IS NOT NULL;
CREATE INDEX IF NOT EXISTS account_procurement_due ON account_procurement_orders(next_poll_at, id) WHERE NOT poll_stopped;
CREATE INDEX IF NOT EXISTS account_procurement_rule_demand ON account_procurement_orders(rule_id, created_at) WHERE demand_blocking;
CREATE INDEX IF NOT EXISTS account_procurement_channel_lease ON account_procurement_orders(channel_id, lease_until);
CREATE INDEX IF NOT EXISTS account_procurement_wallet_orders ON account_procurement_orders(wallet_key, budget_state, spent_at);

CREATE TABLE IF NOT EXISTS account_procurement_events (
    id BIGSERIAL PRIMARY KEY,
    order_id UUID NOT NULL REFERENCES account_procurement_orders(id),
    kind TEXT NOT NULL,
    detail JSONB NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS account_procurement_events_order ON account_procurement_events(order_id, id);

-- Availability routing can occur before any paid order exists. Keep its
-- evidence separate, then reference its UUID from the backup order snapshot.
CREATE TABLE IF NOT EXISTS account_procurement_routing_events (
    id UUID PRIMARY KEY,
    rule_id BIGINT NOT NULL REFERENCES account_procurement_rules(id),
    detail JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS account_procurement_routing_rule ON account_procurement_routing_events(rule_id, created_at);
