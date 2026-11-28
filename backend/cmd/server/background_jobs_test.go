package main

import (
	"context"
	"testing"
)

func TestStartOptionalBackgroundServicesDisabled(t *testing.T) {
	t.Setenv("SUB2API_DISABLE_BACKGROUND_JOBS", "true")
	t.Setenv("SUB2API_ENABLE_REQUEST_AUDIT", "false")
	pluginStarted, promptAuditStarted := false, false

	startOptionalBackgroundServices(
		func(context.Context) error { pluginStarted = true; return nil },
		func(context.Context) error { promptAuditStarted = true; return nil },
	)

	if pluginStarted || promptAuditStarted {
		t.Fatalf("background services started with disable switch: plugin=%t prompt_audit=%t", pluginStarted, promptAuditStarted)
	}
}

func TestServingCanaryStartsRequestAuditWithoutMaintenanceJobs(t *testing.T) {
	t.Setenv("SUB2API_DISABLE_BACKGROUND_JOBS", "true")
	t.Setenv("SUB2API_ENABLE_REQUEST_AUDIT", "true")
	for _, testMode := range []string{"false", "true"} {
		t.Setenv("CRYPTO_ADMIN_TEST_MODE", testMode)
		pluginStarted, auditStarted := false, false
		startOptionalBackgroundServices(
			func(context.Context) error { pluginStarted = true; return nil },
			func(context.Context) error { auditStarted = true; return nil },
		)
		if pluginStarted || auditStarted != (testMode == "false") {
			t.Fatalf("test mode %s: maintenance=%t audit=%t", testMode, pluginStarted, auditStarted)
		}
	}
}

func TestStartOptionalBackgroundServicesDefault(t *testing.T) {
	t.Setenv("SUB2API_DISABLE_BACKGROUND_JOBS", "")
	t.Setenv("CRYPTO_ADMIN_TEST_MODE", "false")
	pluginStarted, promptAuditStarted := false, false

	startOptionalBackgroundServices(
		func(context.Context) error { pluginStarted = true; return nil },
		func(context.Context) error { promptAuditStarted = true; return nil },
	)

	if !pluginStarted || !promptAuditStarted {
		t.Fatalf("background services did not preserve default startup: plugin=%t prompt_audit=%t", pluginStarted, promptAuditStarted)
	}
}

func TestCryptoAdminTestModeDisablesOptionalBackgroundServices(t *testing.T) {
	t.Setenv("SUB2API_DISABLE_BACKGROUND_JOBS", "false")
	t.Setenv("CRYPTO_ADMIN_TEST_MODE", "true")
	pluginStarted, promptAuditStarted := false, false

	startOptionalBackgroundServices(
		func(context.Context) error { pluginStarted = true; return nil },
		func(context.Context) error { promptAuditStarted = true; return nil },
	)

	if pluginStarted || promptAuditStarted {
		t.Fatalf("test-mode background services started: plugin=%t prompt_audit=%t", pluginStarted, promptAuditStarted)
	}
}
