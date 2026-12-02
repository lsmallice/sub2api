package service

import (
	"context"
	"time"
)

// Install through OpenAIGatewayService.SetNativeSmartWSObserver. The transport
// marks handled outcomes only after this callback; the general Gin observer
// suppresses their terminal report while still handling a safe HTTP fallback.
func (s *AccountOperationsService) ObserveNativeSmartWSOutcome(ctx context.Context, o NativeSmartWSOutcome) {
	if s == nil || !s.ObservationEnabled() {
		return
	}
	status := o.Status
	if o.HandshakeStatus >= 400 || !o.Dispatched && status == 0 {
		status = o.HandshakeStatus
	}
	code := AccountHealthErrorCode(o.ErrorCode)
	class := AccountHealthProtocolErrorClass(status, code, "", o.TerminalEvent)
	if o.Cancelled {
		class = "canceled"
	}
	if !o.Success && class == "unknown" {
		switch {
		case o.Uncertain:
			class = "account_transport"
		case o.Completed:
			class = "account_upstream"
		}
	}
	if !o.Dispatched && !o.Completed && status == 0 {
		return
	}
	now := time.Now().UTC()
	s.ObserveOutcome(AccountOperationsOutcome{AttemptID: o.AttemptID, AccountID: o.AccountID, GroupID: o.GroupID, StartedAt: now.Add(-o.Duration), CompletedAt: now, Terminal: true, Success: o.Success && o.Completed && !o.Cancelled, ErrorClass: class, ErrorCode: code, StatusCode: status, Protocol: "responses", EvidenceEpoch: accountOperationsEvidenceEpochFrom(ctx)})
}
