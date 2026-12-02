package service

import (
	"context"
	"net/netip"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
)

// BindAdmission is called only with a durable accepted order. Preparing a quote
// or losing the reservation race never persists a snapshot or allocates IPv6.
func (s *AccountOperationsService) BindAdmission(ctx context.Context, orderID string, snapshot AdmissionSnapshot) error {
	if len(orderID) == 0 || len(orderID) > 160 || strings.ContainsAny(orderID, "\r\n\x00") || ValidateAccountAdmissionSnapshot(snapshot) != nil {
		return ErrAccountOperationsInvalid
	}
	return s.repo.BindAdmission(ctx, orderID, snapshot)
}

func ValidateAccountAdmissionSnapshot(v AdmissionSnapshot) error {
	if v.Version != 1 || v.ID == "" || len(v.ID) > 80 || v.CreatedAt.IsZero() || v.Platform != PlatformOpenAI || validateAutomationGroups(v.GroupIDs, true) != nil || v.Concurrency < 1 || v.Concurrency > 10000 || v.Priority < 0 || v.Priority > 10000 || v.LoadFactor < 1 || v.LoadFactor > 10000 || !slices.Contains([]string{"off", "ctx_pool", "passthrough", "http_bridge"}, v.WSMode) {
		return ErrAccountOperationsInvalid
	}
	switch v.ProxyMode {
	case "direct":
		if v.ProxyID != nil || v.IPv6Prefix != "" || v.IPv6Interface != "" {
			return ErrAccountOperationsInvalid
		}
	case "fixed":
		if v.ProxyID == nil || *v.ProxyID <= 0 {
			return ErrAccountOperationsInvalid
		}
	case "auto_ipv6":
		if v.ProxyID != nil || v.IPv6Prefix == "" || v.IPv6Interface == "" {
			return ErrAccountOperationsInvalid
		}
	default:
		return ErrAccountOperationsInvalid
	}
	if v.IPv6Prefix != "" || v.IPv6Interface != "" {
		prefix, err := netip.ParsePrefix(v.IPv6Prefix)
		if err != nil || !prefix.Addr().Is6() || prefix != prefix.Masked() || v.IPv6Interface == "" || len(v.IPv6Interface) > 15 || strings.ContainsAny(v.IPv6Interface, " /\\\x00\r\n\t") {
			return ErrAccountOperationsInvalid
		}
	}
	if v.RequireVerification && (strings.TrimSpace(v.AdmissionModel) == "" || len(v.AdmissionModel) > 200 || strings.ContainsAny(v.AdmissionModel, "\r\n\x00")) {
		return ErrAccountOperationsInvalid
	}
	return nil
}

func (s *AccountOperationsService) freezeAdmissionEgress(ctx context.Context, v *AdmissionSnapshot) error {
	c := nativeIPv6For(s.proxies)
	auto := v.ProxyID != nil && *v.ProxyID == AutoIPv6ProxyID
	if v.ProxyID == nil {
		var err error
		auto, err = c.Automatic(ctx)
		if err != nil {
			return err
		}
	}
	needsPool := auto
	if auto {
		v.ProxyMode, v.ProxyID = "auto_ipv6", nil
	} else if v.ProxyID == nil || *v.ProxyID == 0 {
		v.ProxyMode, v.ProxyID = "direct", nil
	} else {
		v.ProxyMode = "fixed"
		p, err := s.proxies.GetByID(ctx, *v.ProxyID)
		if err != nil {
			return err
		}
		if p == nil || !p.IsActive() {
			return ErrAccountOperationsInvalid
		}
		needsPool = p.Protocol == nativeipv6.Scheme
	}
	if needsPool {
		if c == nil || c.manager == nil {
			return ErrAccountOperationsInvalid
		}
		v.IPv6Prefix, v.IPv6Interface = c.manager.PoolIdentity()
	}
	return ValidateAccountAdmissionSnapshot(*v)
}

func (s *AccountOperationsService) finishDeliveryEgress(ctx context.Context, d DeliveryAdmission, out DeliveryAdmissionResult) (DeliveryAdmissionResult, error) {
	b, err := s.repo.DeliveryEgress(ctx, d)
	if err != nil {
		return out, err
	}
	if !b.Pending {
		return out, nil
	}
	proxyID, err := s.resolveDeliveryEgress(ctx, b)
	if err != nil {
		// The already-persisted account remains quarantined. No direct route is
		// selected, and the same stable allocation key is reused after a crash.
		out.Reason = "admission_egress_unavailable"
		return out, nil
	}
	return s.repo.CompleteDeliveryEgress(ctx, b, proxyID)
}

func (s *AccountOperationsService) resolveDeliveryEgress(ctx context.Context, b AccountDeliveryEgress) (*int64, error) {
	v := b.Snapshot
	c := nativeIPv6For(s.proxies)
	if v.IPv6Prefix != "" || v.ProxyMode == "auto_ipv6" {
		if c == nil || c.manager == nil {
			return nil, ErrAccountOperationsInvalid
		}
		prefix, device := c.manager.PoolIdentity()
		if prefix != v.IPv6Prefix || device != v.IPv6Interface {
			return nil, ErrAccountOperationsConflict
		}
	}
	if v.ProxyMode == "auto_ipv6" {
		p, err := c.Allocate(ctx, b.OperationKey)
		if err != nil {
			return nil, err
		}
		if p == nil || !p.IsActive() || p.Protocol != nativeipv6.Scheme {
			return nil, ErrAccountOperationsInvalid
		}
		return &p.ID, nil
	}
	if v.ProxyMode != "fixed" || v.ProxyID == nil || s.proxies == nil {
		return nil, ErrAccountOperationsInvalid
	}
	p, err := s.proxies.GetByID(ctx, *v.ProxyID)
	if err != nil {
		return nil, err
	}
	if p == nil || !p.IsActive() {
		return nil, ErrAccountOperationsInvalid
	}
	if p.Protocol == nativeipv6.Scheme {
		if c == nil || c.manager == nil || v.IPv6Prefix == "" {
			return nil, ErrAccountOperationsInvalid
		}
		if err = c.manager.Ensure(ctx, p.Host); err != nil {
			return nil, err
		}
	}
	return v.ProxyID, nil
}
