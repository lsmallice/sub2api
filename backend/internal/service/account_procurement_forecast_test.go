package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func forecastIntPtr(v int) *int { return &v }

func healthyCapacity(id int64, capacity, inUse int, lease time.Time) ProcurementAccountCapacity {
	leaseCopy := lease
	return ProcurementAccountCapacity{AccountID: id, HealthyOAuth: true, Capacity: capacity, InUse: inUse, LeaseExpiresAt: &leaseCopy}
}

func forecastSnapshot(now time.Time, accounts ...ProcurementAccountCapacity) *ProcurementHealthSnapshot {
	return &ProcurementHealthSnapshot{Version: "v1", Complete: true, ObservedAt: now, ValidUntil: now.Add(time.Minute), Accounts: accounts}
}

// A group can meet its account target and still be saturated: the capacity
// trigger must buy one account, but only after the pressure has been observed
// for the whole window.
func TestProcurementForecastCapacityPressureTriggersPurchase(t *testing.T) {
	now := time.Now().UTC()
	later := now.Add(48 * time.Hour)
	rule := AccountProcurementRule{ID: 1, ReserveTarget: 2, ForecastHours: 24, MaxInFlight: 2}
	snapshot := forecastSnapshot(now,
		healthyCapacity(1, 100, 75, later),
		healthyCapacity(2, 100, 75, later),
	)
	recent := now.Add(-time.Second)
	settled := now.Add(-2 * time.Minute)
	// 150 of 200 slots used is 75%: below the default 80% trigger.
	require.Equal(t, 0, forecastProcurement(rule, snapshot, &ProcurementRuleState{CapacityHighSince: &settled}, now).Deficit)
	snapshot.Accounts[1].InUse = 85
	require.Equal(t, 0, forecastProcurement(rule, snapshot, &ProcurementRuleState{CapacityHighSince: &recent}, now).Deficit, "a single burst must not buy")
	require.Equal(t, 0, forecastProcurement(rule, snapshot, &ProcurementRuleState{}, now).Deficit, "pressure with no recorded start must not buy")
	forecast := forecastProcurement(rule, snapshot, &ProcurementRuleState{CapacityHighSince: &settled}, now)
	require.Equal(t, 2, forecast.FutureReserve)
	require.Equal(t, 1, forecast.Deficit, "sustained 80% use must buy exactly one account")
	require.Equal(t, "capacity", forecast.Trigger)
	// The trigger is idempotent: an order already in flight covers it.
	require.Equal(t, 0, forecastProcurement(rule, snapshot, &ProcurementRuleState{InFlight: 1, CapacityHighSince: &settled}, now).Deficit)
}

// The observation clock only starts once and only while pressure holds.
func TestProcurementCapacityObservationClock(t *testing.T) {
	now := time.Now().UTC()
	later := now.Add(48 * time.Hour)
	rule := AccountProcurementRule{ID: 1, ReserveTarget: 1, MaxInFlight: 2}
	snapshot := forecastSnapshot(now, healthyCapacity(1, 100, 90, later))
	require.Equal(t, &now, procurementCapacityObservation(rule, snapshot, nil, now), "the first sighting starts the clock")
	later_since := now.Add(-time.Hour)
	require.Equal(t, &later_since, procurementCapacityObservation(rule, snapshot, &ProcurementRuleState{CapacityHighSince: &later_since}, now), "an existing clock is kept")
	snapshot.Accounts[0].InUse = 10
	require.Nil(t, procurementCapacityObservation(rule, snapshot, &ProcurementRuleState{CapacityHighSince: &later_since}, now), "pressure dropping below the threshold clears the clock")
}

func TestProcurementForecastCapacityThresholdIsConfigurable(t *testing.T) {
	now := time.Now().UTC()
	later := now.Add(48 * time.Hour)
	settled := now.Add(-2 * time.Minute)
	snapshot := forecastSnapshot(now, healthyCapacity(1, 100, 60, later))
	base := AccountProcurementRule{ID: 1, ReserveTarget: 1, ForecastHours: 24, MaxInFlight: 2}
	state := &ProcurementRuleState{CapacityHighSince: &settled}
	require.Equal(t, 0, forecastProcurement(base, snapshot, state, now).Deficit)
	base.CapacityUsedPercent = 50
	require.Equal(t, 1, forecastProcurement(base, snapshot, state, now).Deficit)
	// A longer observation window keeps a two-minute-old reading from buying.
	base.CapacityObservedSeconds = 300
	require.Equal(t, 0, forecastProcurement(base, snapshot, state, now).Deficit)
}

// An account that is nearly out of quota still counts as healthy, but it cannot
// satisfy the reserve: the purchase happens ahead of the quota running out.
func TestProcurementForecastExcludesExhaustedQuota(t *testing.T) {
	now := time.Now().UTC()
	later := now.Add(48 * time.Hour)
	rule := AccountProcurementRule{ID: 1, ReserveTarget: 2, ForecastHours: 24, MaxInFlight: 2}
	full := healthyCapacity(1, 10, 0, later)
	full.QuotaHeadroomPercent = forecastIntPtr(80)
	low := healthyCapacity(2, 10, 0, later)
	low.QuotaHeadroomPercent = forecastIntPtr(10)
	forecast := forecastProcurement(rule, forecastSnapshot(now, full, low), &ProcurementRuleState{}, now)
	require.Equal(t, 1, forecast.FutureReserve)
	require.Equal(t, 1, forecast.Deficit)
	require.Equal(t, "quota", forecast.Trigger)
	// Unknown headroom is neither excluded nor treated as zero.
	unknown := healthyCapacity(2, 10, 0, later)
	require.Equal(t, 2, forecastProcurement(rule, forecastSnapshot(now, full, unknown), &ProcurementRuleState{}, now).FutureReserve)
	rule.QuotaRemainingPercent = 5
	require.Equal(t, 2, forecastProcurement(rule, forecastSnapshot(now, full, low), &ProcurementRuleState{}, now).FutureReserve)
}

// A lease expiring inside the health window leaves the group without that
// account, so the forecast replaces it rather than treating it as reserve.
func TestProcurementForecastExcludesLeaseEndingSoon(t *testing.T) {
	now := time.Now().UTC()
	rule := AccountProcurementRule{ID: 1, ReserveTarget: 2, ForecastHours: 24, MaxInFlight: 2}
	snapshot := func() *ProcurementHealthSnapshot {
		return forecastSnapshot(now,
			healthyCapacity(1, 10, 0, now.Add(36*time.Hour)),
			healthyCapacity(2, 10, 0, now.Add(72*time.Hour)),
		)
	}
	// Both leases outlive the 24 hour forecast window, so both count.
	require.Equal(t, 2, forecastProcurement(rule, snapshot(), &ProcurementRuleState{}, now).FutureReserve)
	// A two day lifespan threshold retires the account that only has 36 hours left.
	rule.LeaseRemainingMinutes = 2 * 24 * 60
	forecast := forecastProcurement(rule, snapshot(), &ProcurementRuleState{}, now)
	require.Equal(t, 1, forecast.FutureReserve)
	require.Equal(t, 1, forecast.Deficit)
	require.Equal(t, "lease", forecast.Trigger)
	// The lease horizon is not a purchase trigger on its own: a rule that
	// already meets its target buys nothing until the retired account is needed.
	rule.ReserveTarget = 1
	require.Equal(t, 0, forecastProcurement(rule, snapshot(), &ProcurementRuleState{}, now).Deficit)
}

// MaxHealthyAccounts is a hard ceiling on how many healthy accounts a group may
// hold; it must also stop the capacity trigger from overshooting.
func TestProcurementForecastHonoursHealthyAccountCeiling(t *testing.T) {
	now := time.Now().UTC()
	later := now.Add(48 * time.Hour)
	rule := AccountProcurementRule{ID: 1, ReserveTarget: 4, ForecastHours: 24, MaxInFlight: 4, MaxHealthyAccounts: 2}
	snapshot := forecastSnapshot(now,
		healthyCapacity(1, 10, 10, later),
		healthyCapacity(2, 10, 10, later),
	)
	forecast := forecastProcurement(rule, snapshot, &ProcurementRuleState{}, now)
	require.Equal(t, 0, forecast.Deficit, "at the healthy ceiling the capacity trigger must not buy")
	rule.MaxHealthyAccounts = 3
	require.Equal(t, 1, forecastProcurement(rule, snapshot, &ProcurementRuleState{}, now).Deficit)
	require.Equal(t, 0, forecastProcurement(rule, snapshot, &ProcurementRuleState{InFlight: 1}, now).Deficit)
}

// In-flight orders are the only limit on how many orders may be open at once.
func TestProcurementForecastCapsInFlight(t *testing.T) {
	now := time.Now().UTC()
	later := now.Add(48 * time.Hour)
	rule := AccountProcurementRule{ID: 1, ReserveTarget: 5, ForecastHours: 24, MaxInFlight: 1}
	snapshot := forecastSnapshot(now, healthyCapacity(1, 10, 0, later))
	require.Equal(t, 1, forecastProcurement(rule, snapshot, &ProcurementRuleState{}, now).Deficit)
	require.Equal(t, 0, forecastProcurement(rule, snapshot, &ProcurementRuleState{InFlight: 1}, now).Deficit)
}
