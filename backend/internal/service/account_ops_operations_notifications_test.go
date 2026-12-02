package service

import (
	"strings"
	"testing"
	"time"
)

func TestOperationsNotificationsAreIndependentAndDefaultOff(t *testing.T) {
	c := defaultAccountOpsConfig()
	c.Enabled, c.Recipient = true, "admin@example.test"
	for _, kind := range []string{"health_paused", "health_recovered", "request_fallback_enabled", "request_fallback_disabled", "request_fallback_unavailable"} {
		if c.Allows(kind) {
			t.Fatalf("%s enabled by default", kind)
		}
	}
	c.HealthChanges = true
	if !c.Allows("health_paused") || c.Allows("request_fallback_enabled") {
		t.Fatal("health and fallback notification selection must be separate")
	}
	c.HealthChanges, c.RequestFallback = false, true
	if c.Allows("health_recovered") || !c.Allows("request_fallback_enabled") {
		t.Fatal("fallback selection should not enable health notifications")
	}
	c.Enabled = false
	if c.Allows("request_fallback_enabled") {
		t.Fatal("notification master switch not respected")
	}
}

func TestOperationsNotificationContainsActionIdentityAndNoRawReason(t *testing.T) {
	s := NewAccountOpsService(nil, nil, nil)
	e := &AccountOpsEvent{AccountID: 42, AccountName: "<test@example.test>", GroupName: "Pro", Kind: "health_paused", Signal: "secret-payload", LastSeen: time.Now()}
	m := s.notificationMessage(e)
	if !strings.Contains(m.plain, "#42") || !strings.Contains(m.plain, "test@example.test") || !strings.Contains(m.plain, "暂停调度") {
		t.Fatalf("missing action or identity: %s", m.plain)
	}
	if strings.Contains(m.html, "<test@example.test>") || strings.Contains(m.plain+m.html+m.markdown, "secret-payload") {
		t.Fatal("notification must escape names and omit raw reason payloads")
	}
	if strings.Contains(m.plain, "余额") {
		t.Fatal("health transition must not appear as a balance alert")
	}
}
