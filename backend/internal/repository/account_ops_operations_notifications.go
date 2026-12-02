package repository

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Source acknowledgement and the unique notification are one statement. Two
// replicas cannot duplicate an event, and a crash cannot acknowledge it without
// its notification record. Nothing here writes account scheduling state.
func (r *accountOpsRepository) ProjectOperationsNotifications(ctx context.Context, config service.AccountOpsConfig) error {
	_, err := r.db.ExecContext(ctx, `WITH claimed AS (
 SELECT id FROM account_operations_events
 WHERE notification_projected_at IS NULL AND kind IN (
  'health_paused','health_recovered','request_fallback_enabled',
  'request_fallback_disabled','request_fallback_unavailable')
 ORDER BY id LIMIT 100 FOR UPDATE SKIP LOCKED
), acknowledged AS (
 UPDATE account_operations_events e SET notification_projected_at=NOW()
 FROM claimed c WHERE e.id=c.id RETURNING e.*
), prepared AS (
 SELECT e.*,CASE WHEN e.kind IN ('health_paused','health_recovered') THEN $1::boolean ELSE $2::boolean END AS enabled
 FROM acknowledged e
)
INSERT INTO account_ops_threshold_events(
 id,episode_id,phase,notification_enabled,account_id,kind,account_name,signal,
 first_seen,last_seen,state,identity,criteria,group_id,group_name)
SELECT 'operations:'||e.id,'operations:'||e.id,
 CASE WHEN e.kind IN ('health_recovered','request_fallback_disabled') THEN 'recovery' ELSE 'alert' END,
 e.enabled,COALESCE(e.account_id,0),e.kind,COALESCE(a.name,''),e.kind,
 e.created_at,e.created_at,CASE WHEN e.enabled THEN 'pending' ELSE 'suppressed' END,
 'operations:'||e.id,'operations:v1',
 CASE WHEN e.group_id IS NULL THEN 'account:'||COALESCE(e.account_id,0) ELSE 'operations:group:'||e.group_id END,
 COALESCE(g.name,'')
FROM prepared e LEFT JOIN accounts a ON a.id=e.account_id LEFT JOIN groups g ON g.id=e.group_id
ON CONFLICT(id) DO NOTHING`, config.Allows("health_paused"), config.Allows("request_fallback_enabled"))
	return err
}
