package service

import (
	"context"
	"errors"
	"strings"
	"time"
)

func validateProcurementJob(job *SupplierJob, order *AccountProcurementOrder) error {
	if job == nil || !supplierIdentifier.MatchString(job.ID) || (order.SupplierOrderID != "" && order.SupplierOrderID != job.ID) || job.DeliveryVersion < 0 {
		return &SupplierProtocolError{Code: "order_mismatch"}
	}
	strict := strings.HasPrefix(order.TemplateVersion, "558669-")
	if (job.Service != "" && job.Service != "refill") || (job.Plan != "" && job.Plan != order.Plan) || (job.Format != "" && job.Format != "sub2api") || (job.Quantity != nil && *job.Quantity != 1) || (job.Price != nil && !job.Price.Equal(order.Price)) || (job.PriceVersion != 0 && job.PriceVersion != order.QuoteVersion) {
		return &SupplierProtocolError{Code: "order_mismatch"}
	}
	if strict && (job.Service != "refill" || job.Plan != order.Plan || job.Format != "sub2api" || job.Quantity == nil || job.Price == nil || job.PriceVersion != order.QuoteVersion) {
		return &SupplierProtocolError{Code: "order_mismatch"}
	}
	switch job.Status {
	case "queued", "processing", "review", "succeeded", "failed", "unavailable":
	default:
		return &SupplierProtocolError{Code: "unknown_supplier_status"}
	}
	return nil
}

func procurementDeliveryReady(order *AccountProcurementOrder) bool {
	if !order.ResultReady {
		return false
	}
	if strings.HasPrefix(order.TemplateVersion, "1208-") {
		return order.SupplierStatus == "succeeded"
	}
	return order.SupplierStatus == "queued" || order.SupplierStatus == "processing" || order.SupplierStatus == "review" || order.SupplierStatus == "succeeded"
}

// Protocol-v1 billing mapping. Raw BillingStatus is retained independently;
// newly introduced provider values are unknown and cannot release a hold.
func procurementBillingState(job *SupplierJob, order *AccountProcurementOrder) string {
	switch job.BillingStatus {
	case "reserved", "held":
		return "reserved"
	case "consumed", "charged":
		return "spent"
	case "released", "refunded", "not_charged":
		return "released"
	case "":
		if strings.HasPrefix(order.TemplateVersion, "1208-") {
			if job.Status == "succeeded" {
				return "spent"
			}
			if job.Status == "failed" && job.Service == "refill" && job.Plan == order.Plan && job.Format == "sub2api" && job.Quantity != nil && *job.Quantity == 1 && job.Price != nil && job.Price.Equal(order.Price) && job.PriceVersion == order.QuoteVersion {
				return "released"
			}
		}
	}
	return "unknown"
}

func procurementWorkerError(order *AccountProcurementOrder, err error) {
	order.ErrorCode = "reconciliation_unavailable"
	if order.SupplierOrderID == "" {
		order.SupplierStatus = "unknown"
	}
	var remote *SupplierProtocolError
	if errors.As(err, &remote) {
		order.ErrorCode = remote.Code
	}
	order.NextPollAt = time.Now().UTC().Add(supplierNextDelay(err))
}

func procurementPendingAdmissionReason(reason string) string {
	// These are operations contract codes, not free-form errors or supplier
	// messages. An unknown value must not expose an allocator error/token.
	switch reason {
	case "awaiting_verified_admission", "admission_egress_pending", "admission_egress_unavailable":
		return reason
	default:
		return "operations_admission_pending"
	}
}

func (s *AccountProcurementService) advance(ctx context.Context, order *AccountProcurementOrder) {
	order.NextPollAt = time.Now().UTC().Add(20 * time.Second)
	defer func() {
		if earliest := time.Now().UTC().Add(20 * time.Second); order.NextPollAt.Before(earliest) {
			order.NextPollAt = earliest
		}
		unblock, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		s.maybeUnblock(unblock, order)
	}()
	if order.AdmissionBoundAt == nil {
		// Only durable orders can bind. A lost acknowledgement repeats the same
		// order and intent; operations must not allocate any egress at this stage.
		if s.operations == nil || s.operations.BindProcurementAdmission(ctx, order.ID, order.AdmissionSnapshot) != nil {
			order.ErrorCode = "admission_binding_unavailable"
			return
		}
		if err := s.repo.MarkAdmissionBound(ctx, order); err != nil {
			order.ErrorCode = "admission_binding_unavailable"
			return
		}
	}
	// This fenced transaction rechecks purchasing after binding, and records
	// possible dispatch before any supplier request. No lock crosses the call.
	if err := s.repo.BeginSupplierAttempt(ctx, order); err != nil {
		order.ErrorCode = "submission_gate_unavailable"
		if errors.Is(err, ErrProcurementDisabled) {
			order.ErrorCode = "purchasing_disabled"
		}
		return
	}
	driver, err := s.suppliers.orderDriver(order)
	if err != nil {
		procurementWorkerError(order, err)
		return
	}
	var job *SupplierJob
	if order.SupplierOrderID == "" {
		job, err = driver.Submit(ctx, order.SubmissionBody, order.IdempotencyKey)
	} else {
		job, err = driver.Status(ctx, order.SupplierOrderID)
	}
	if err != nil {
		procurementWorkerError(order, err)
		return
	}
	// Retain an identifiable acknowledgement even when other fields mismatch:
	// future work only polls that task, never buys a replacement by accident.
	if order.SupplierOrderID == "" && job != nil && supplierIdentifier.MatchString(job.ID) {
		order.SupplierOrderID = job.ID
	}
	if err = validateProcurementJob(job, order); err != nil {
		order.ResultReady = false
		procurementWorkerError(order, err)
		return
	}
	order.SupplierStatus, order.EntitlementStatus, order.BillingStatus = job.Status, job.EntitlementStatus, job.BillingStatus
	order.BillingState = procurementBillingState(job, order)
	order.ResultReady, order.DeliveryVersion, order.ErrorCode = job.ResultReady, job.DeliveryVersion, ""
	if order.LeaseExpiresAt == nil && job.ExpiresAt != nil {
		order.LeaseExpiresAt = job.ExpiresAt
	}
	if order.AccountID == 0 && job.Email != "" && order.Identity == "" {
		order.Identity = strings.ToLower(strings.TrimSpace(job.Email))
	}
	// A known failed task alone permits procurement failover. An admitted or
	// charged task cannot release money or masquerade as a failed purchase.
	if (job.Status == "failed" || job.Status == "unavailable") && order.AccountID == 0 && order.BillingState == "released" {
		order.BudgetState, order.DemandBlocking, order.PollStopped = "released", false, true
		return
	}
	if order.BillingState == "spent" {
		if order.BudgetState == "reserved" {
			order.BudgetState = "spent"
		}
	}
	if !procurementDeliveryReady(order) {
		s.maybeUnblock(ctx, order)
		return
	}
	version := job.DeliveryVersion
	if strings.HasPrefix(order.TemplateVersion, "1208-") && version == 0 {
		version = 1
	}
	if version <= 0 {
		order.AdmissionStatus = "manual_review"
		order.ErrorCode = "delivery_version_unknown"
		s.maybeUnblock(ctx, order)
		return
	}
	if order.AccountID > 0 && order.AdmissionStatus == "admitted" && version <= order.AppliedVersion {
		order.NextPollAt = time.Now().UTC().Add(2 * time.Minute)
		return
	}
	delivery, err := driver.Delivery(ctx, order.SupplierOrderID)
	if err != nil {
		order.DownloadStatus = "retry"
		procurementWorkerError(order, err)
		return
	}
	order.DownloadStatus = "downloaded"
	if delivery == nil || delivery.Identity == "" || (order.Identity != "" && order.Identity != delivery.Identity) || (job.Email != "" && !strings.EqualFold(strings.TrimSpace(job.Email), delivery.Identity)) {
		order.AdmissionStatus, order.ErrorCode = "manual_review", "delivery_identity_mismatch"
		return
	}
	order.Identity = delivery.Identity
	if order.LeaseExpiresAt == nil {
		order.LeaseExpiresAt = delivery.LeaseExpiresAt
	}
	if order.AccountID == 0 && delivery.LeaseExpiresAt != nil && order.LeaseExpiresAt != nil && delivery.LeaseExpiresAt.Before(*order.LeaseExpiresAt) {
		order.LeaseExpiresAt = delivery.LeaseExpiresAt
	}
	if order.LeaseExpiresAt == nil {
		order.AdmissionStatus, order.ErrorCode = "manual_review", "real_lease_unknown"
		s.maybeUnblock(ctx, order)
		return
	}
	if order.AccountID == 0 && !order.LeaseExpiresAt.After(time.Now()) {
		order.AdmissionStatus, order.ErrorCode = "manual_review", "real_lease_expired"
		s.maybeUnblock(ctx, order)
		return
	}
	if s.operations == nil {
		order.AdmissionStatus, order.ErrorCode = "pending", "operations_unavailable"
		return
	}
	result, err := s.operations.AdmitProcurementDelivery(ctx, ProcurementAdmission{OrderID: order.ID, ChannelID: order.ChannelID, SupplierOrderID: order.SupplierOrderID, DeliveryVersion: version, Identity: delivery.Identity, LeaseExpiresAt: order.LeaseExpiresAt, Snapshot: order.AdmissionSnapshot, Credentials: delivery.Credentials})
	if err != nil || result == nil {
		order.AdmissionStatus, order.ErrorCode = "retry", "admission_unavailable"
		return
	}
	if result.State == "pending_admission" {
		if result.AccountID > 0 {
			order.AccountID, order.AppliedVersion = result.AccountID, version
		}
		order.AdmissionStatus = "pending_admission"
		order.ErrorCode = procurementPendingAdmissionReason(result.Reason)
		return
	}
	if result.State != "admitted" || result.AccountID <= 0 {
		order.AdmissionStatus, order.ErrorCode = "manual_review", "admission_review"
		s.maybeUnblock(ctx, order)
		return
	}
	order.AccountID, order.AppliedVersion, order.AdmissionStatus = result.AccountID, version, "admitted"
	order.DemandBlocking = false
	order.NextPollAt = time.Now().UTC().Add(2 * time.Minute)
	// Downloaded and admitted do not imply charged or confirmed entitlement.
}

func (s *AccountProcurementService) maybeUnblock(ctx context.Context, order *AccountProcurementOrder) {
	if order.RuleID <= 0 || !order.DemandBlocking || order.SubmissionStartedAt == nil {
		return
	}
	rules, err := s.repo.Rules(ctx)
	if err != nil {
		return
	}
	for _, rule := range rules {
		if rule.ID == order.RuleID && rule.UnblockAfterMinutes > 0 && time.Since(*order.SubmissionStartedAt) >= time.Duration(rule.UnblockAfterMinutes)*time.Minute {
			// The repository records the event and retains budget/polling. This
			// remains valid if the current worker dies before saving progress.
			if s.repo.Unblock(ctx, order.ID) == nil {
				order.DemandBlocking = false
			}
			return
		}
	}
}
