package service

import (
	"os"
	"strings"
)

const disableBackgroundJobsEnv = "SUB2API_DISABLE_BACKGROUND_JOBS"

// BackgroundJobsDisabled reports whether this process must leave proactive
// maintenance and shared work queues to the production workers. Test mode is
// always read-only for background work, even if the explicit switch is omitted.
// This does not stop jobs that are already running.
func BackgroundJobsDisabled() bool {
	return CryptoAdminTestMode() || parseDebugEnvBool(os.Getenv(disableBackgroundJobsEnv))
}

// RequestAuditEnabled allows a serving canary to consume its own moderation
// queue and run prompt audit without becoming a maintenance or billing owner.
func RequestAuditEnabled() bool {
	return !BackgroundJobsDisabled() || (!CryptoAdminTestMode() &&
		strings.EqualFold(strings.TrimSpace(os.Getenv("SUB2API_ENABLE_REQUEST_AUDIT")), "true"))
}

// startBackgroundJob keeps providers fully wired without starting their jobs.
// Existing per-service switches still apply inside start when jobs are allowed.
func startBackgroundJob(start func()) {
	if !BackgroundJobsDisabled() && start != nil {
		start()
	}
}
