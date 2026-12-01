package admin

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLocalReasoningPlanRequestIgnoresServerOwnedResponseFields(t *testing.T) {
	var request localReasoningPlanRequest
	err := json.Unmarshal([]byte(`{
		"id":0,"account_id":2289,"model":"gpt-6.1-sol","enabled":false,
		"interval_minutes":60,"action":"observe","auto_restore":false,"revision":0,
		"judge_kind":"local","judge_group_id":0,"judge_model":"",
		"pause_scope":"model","target_group_id":0,
		"last_outcome":"","next_run_at":""
	}`), &request)
	require.NoError(t, err)

	plan := request.plan()
	require.EqualValues(t, 2289, plan.AccountID)
	require.Equal(t, "gpt-6.1-sol", plan.Model)
	require.True(t, plan.NextRunAt.IsZero())
	require.Empty(t, plan.LastOutcome)
}
