-- Sustained capacity observation plus a per-order replenishment reason.
-- Capacity pressure must hold for a configured window before it can buy: a
-- single burst must not trigger a purchase, and the first sighting only starts
-- the clock. The clock is per rule and independent of rule revisions.
CREATE TABLE IF NOT EXISTS account_procurement_rule_observations (
    rule_id BIGINT PRIMARY KEY REFERENCES account_procurement_rules(id) ON DELETE CASCADE,
    capacity_high_since TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Why an order exists: target deficit, lease expiry, quota headroom or sustained
-- capacity pressure. Empty stays for orders reserved before this column existed.
ALTER TABLE account_procurement_orders ADD COLUMN IF NOT EXISTS trigger TEXT NOT NULL DEFAULT '';
