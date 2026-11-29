-- Address allocation is persistent and never recycled, including soft deletes.
CREATE UNIQUE INDEX IF NOT EXISTS idx_proxies_native_ipv6_host
    ON proxies(host) WHERE protocol = 'ipv6';

CREATE OR REPLACE FUNCTION enforce_native_ipv6_account_owner() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE p proxies%ROWTYPE;
BEGIN
    IF NEW.proxy_id IS NULL OR NEW.deleted_at IS NOT NULL THEN RETURN NEW; END IF;
    -- Serialize binding against deletion, without locking unrelated proxy rows.
    IF NOT EXISTS (SELECT 1 FROM proxies WHERE id=NEW.proxy_id AND protocol='ipv6') THEN RETURN NEW; END IF;
    PERFORM pg_advisory_xact_lock(736196, (NEW.proxy_id % 2147483647)::integer);
    SELECT * INTO p FROM proxies WHERE id=NEW.proxy_id FOR SHARE;
    IF p.deleted_at IS NOT NULL OR p.status<>'active' THEN
        RAISE EXCEPTION 'Ipv6 source is unavailable' USING ERRCODE='23514';
    END IF;
    IF NEW.platform<>'openai' OR NEW.type<>'oauth' THEN
        RAISE EXCEPTION 'Ipv6 only supports OpenAI OAuth accounts' USING ERRCODE='23514';
    END IF;
    IF EXISTS (SELECT 1 FROM accounts a WHERE a.proxy_id=NEW.proxy_id AND a.deleted_at IS NULL
        AND a.id<>NEW.id AND COALESCE(a.parent_account_id,a.id)<>COALESCE(NEW.parent_account_id,NEW.id)) THEN
        RAISE EXCEPTION 'Ipv6 source is already assigned to another account' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER native_ipv6_account_owner BEFORE INSERT OR UPDATE OF proxy_id,platform,type,parent_account_id,deleted_at
    ON accounts FOR EACH ROW EXECUTE FUNCTION enforce_native_ipv6_account_owner();

CREATE OR REPLACE FUNCTION protect_native_ipv6_proxy() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP='DELETE' THEN
        IF OLD.protocol='ipv6' THEN RAISE EXCEPTION 'Ipv6 allocation records must be retained' USING ERRCODE='23514'; END IF;
        RETURN OLD;
    END IF;
    IF OLD.protocol='ipv6' OR NEW.protocol='ipv6' THEN
        IF NEW.protocol<>OLD.protocol OR NEW.host<>OLD.host OR NEW.port<>0
            OR COALESCE(NEW.username,'')<>'' OR COALESCE(NEW.password,'')<>''
            OR NEW.expires_at IS NOT NULL OR NEW.backup_proxy_id IS NOT NULL OR NEW.fallback_mode<>'none' THEN
            RAISE EXCEPTION 'Ipv6 source identity and fallback are immutable' USING ERRCODE='23514';
        END IF;
        IF NEW.deleted_at IS NOT NULL AND OLD.deleted_at IS NULL
            AND EXISTS (SELECT 1 FROM accounts WHERE proxy_id=OLD.id AND deleted_at IS NULL) THEN
            RAISE EXCEPTION 'Ipv6 source is in use' USING ERRCODE='23514';
        END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER native_ipv6_proxy_protection BEFORE UPDATE OR DELETE ON proxies
    FOR EACH ROW EXECUTE FUNCTION protect_native_ipv6_proxy();
