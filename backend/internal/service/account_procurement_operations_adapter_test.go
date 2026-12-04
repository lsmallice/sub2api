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

func TestParseProcurementAdmissionOverridesDefaultsPlatform(t *testing.T) {
	// The admin purchase form sends no platform, and every supplier-v1
	// connection delivers OpenAI OAuth, so an omitted platform must resolve as
	// openai instead of rejecting the whole admission snapshot.
	got, err := parseProcurementAdmissionOverrides([]byte(`{}`))
	if err != nil {
		t.Fatalf("empty overrides: %v", err)
	}
	if got.Platform != PlatformOpenAI {
		t.Fatalf("platform = %q, want %q", got.Platform, PlatformOpenAI)
	}
	explicit, err := parseProcurementAdmissionOverrides([]byte(`{"platform":"anthropic"}`))
	if err != nil {
		t.Fatalf("explicit platform: %v", err)
	}
	if explicit.Platform != "anthropic" {
		t.Fatalf("explicit platform = %q", explicit.Platform)
	}
}
