-- Expand native egress to every platform and account type without changing leases.
CREATE OR REPLACE FUNCTION enforce_native_ipv6_account_owner() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE p proxies%ROWTYPE;
BEGIN
    IF NEW.proxy_id IS NULL OR NEW.deleted_at IS NOT NULL THEN RETURN NEW; END IF;
    IF NOT EXISTS (SELECT 1 FROM proxies WHERE id=NEW.proxy_id AND protocol='ipv6') THEN RETURN NEW; END IF;
    PERFORM pg_advisory_xact_lock(736196, (NEW.proxy_id % 2147483647)::integer);
    SELECT * INTO p FROM proxies WHERE id=NEW.proxy_id FOR SHARE;
    IF p.deleted_at IS NOT NULL OR p.status<>'active' THEN
        RAISE EXCEPTION 'Ipv6 source is unavailable' USING ERRCODE='23514';
    END IF;
    IF EXISTS (SELECT 1 FROM accounts a WHERE a.proxy_id=NEW.proxy_id AND a.deleted_at IS NULL
        AND a.id<>NEW.id AND COALESCE(a.parent_account_id,a.id)<>COALESCE(NEW.parent_account_id,NEW.id)) THEN
        RAISE EXCEPTION 'Ipv6 source is already assigned to another account' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END $$;
