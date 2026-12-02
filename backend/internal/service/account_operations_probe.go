package service

import (
	"context"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const accountOperationsProbeKey = "account_operations_verified_probe"

type accountOperationsProbe struct{ terminal, failed bool }

// Wire once before serving. The existing account test endpoint becomes the
// explicit evidence source for recovery, using strict terminal validation.
func (s *AccountTestService) SetAccountOperations(operations *AccountOperationsService) {
	if s != nil {
		s.accountOperations = operations
	}
}

func (s *AccountTestService) beginAccountOperationsProbe(c *gin.Context, a *Account, mode string) func(error) {
	noop := func(error) {}
	if c != nil && c.Request != nil && isManagedAccountAdmissionProbe(c.Request.Context()) {
		return noop
	}
	if s.accountOperations == nil || a == nil || a.IsSyntheticUITest() || !slices.Contains([]string{PlatformOpenAI, PlatformAnthropic, PlatformGemini}, a.Platform) || !slices.Contains([]string{"", "default", "text"}, mode) || !s.accountOperations.ObservationEnabled() && !HasAccountOperationsPause(a) {
		return noop
	}
	c.Set(localQualityStrictKey, true)
	probe := &accountOperationsProbe{}
	c.Set(accountOperationsProbeKey, probe)
	observationContext, epoch := s.accountOperations.BeginObservation(c.Request.Context())
	c.Request = c.Request.WithContext(observationContext)
	started := time.Now().UTC()
	return func(err error) {
		if c.Request.Context().Err() != nil {
			return
		}
		e := AccountOperationsOutcome{AttemptID: uuid.NewString(), AccountID: a.ID, StartedAt: started, CompletedAt: time.Now().UTC(), Terminal: true, Success: err == nil && probe.terminal && !probe.failed && c.GetBool(localQualityTerminalKey), VerifiedProbe: true, ErrorClass: "probe_failed", EvidenceEpoch: &epoch}
		ctx, done := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 3*time.Second)
		defer done()
		if s.accountOperations.RecordOutcome(ctx, e) != nil {
			s.accountOperations.degraded.Store(true)
		}
	}
}
func observeAccountOperationsProbeEvent(c *gin.Context, event TestEvent) {
	value, ok := c.Get(accountOperationsProbeKey)
	if !ok {
		return
	}
	probe, ok := value.(*accountOperationsProbe)
	if !ok {
		return
	}
	if event.Type == "error" || event.Type == "test_complete" && !event.Success {
		probe.failed = true
	}
	if event.Type == "test_complete" && event.Success {
		probe.terminal = true
	}
}
