package service

import (
	"testing"
	"time"
)

func TestProcurementSnapshotUsesOperationsHealthWithoutFallbackCapacity(t *testing.T) {
	now := time.Now().UTC()
	nearLease := now.Add(10 * time.Minute)
	snapshot := AccountOperationsSnapshot{
		Revision: 7, Known: true, ObservedAt: now, FreshUntil: now.Add(time.Minute),
		Accounts: []AccountHealthSnapshot{
			{AccountID: 1, Health: "healthy", Concurrency: 20, LeaseKnown: true, LeaseUntil: &nearLease},
			{AccountID: 2, Health: "paused", Concurrency: 50},
		},
		Fallback: []AccountFallbackDemand{{AccountID: 3, GroupID: 1, State: "active"}},
	}
	got := procurementSnapshotFromOperations(snapshot)
	if !got.Complete || len(got.Accounts) != 2 || got.Accounts[1].HealthyOAuth || !got.Accounts[0].HealthyOAuth {
		t.Fatalf("health/fallback boundary violated: %+v", got)
	}
	if got.Accounts[0].LeaseExpiresAt != &nearLease {
		t.Fatal("lease forecast belongs to procurement, not health adapter")
	}
	if got.Accounts[1].LeaseExpiresAt != nil {
		t.Fatal("unknown lease must stay unknown")
	}
	snapshot.Accounts[1].Health = "unknown"
	if procurementSnapshotFromOperations(snapshot).Complete {
		t.Fatal("unknown account must not silently turn into a zero healthy count")
	}
	snapshot.Accounts[1].Health, snapshot.Degraded = "healthy", true
	if procurementSnapshotFromOperations(snapshot).Complete {
		t.Fatal("degraded observations must prevent purchasing from incomplete capacity")
	}
}
