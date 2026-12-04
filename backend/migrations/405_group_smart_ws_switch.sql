-- SmartWS is now a per-group switch instead of a deployment-wide allowlist.
-- Existing deployments keep working: NATIVE_SMARTWS_GROUP_IDS is still honoured
-- as a fallback, and the group flag wins when it is on.
ALTER TABLE groups ADD COLUMN IF NOT EXISTS smart_ws_enabled BOOLEAN NOT NULL DEFAULT FALSE;
