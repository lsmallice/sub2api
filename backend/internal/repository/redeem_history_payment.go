package repository

import (
	"context"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Resolve both legacy balance rows and newer payment_balance rows in one query
// limited to this page. A prefix alone is not proof of payment ownership.
func (r *redeemCodeRepository) populateHistoryPaymentTypes(ctx context.Context, userID int64, items []service.RedeemCode) error {
	args := []any{userID}
	placeholders := make([]string, 0, len(items))
	byID := make(map[int64]*service.RedeemCode, len(items))
	for i := range items {
		item := &items[i]
		if item.Type != service.RedeemTypeBalance && item.Type != service.RedeemTypePaymentBalance {
			continue
		}
		args = append(args, item.ID)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
		byID[item.ID] = item
	}
	if len(byID) == 0 {
		return nil
	}
	rows, err := clientFromContext(ctx, r.client).QueryContext(ctx, `
SELECT rc.id, po.payment_type
FROM redeem_codes rc
JOIN payment_orders po ON po.user_id = rc.used_by AND po.order_type = 'balance'
  AND po.recharge_code <> '' AND (
    (COALESCE(rc.code_hash, '') <> '' AND rc.code_hash = encode(sha256(convert_to(trim(po.recharge_code), 'UTF8')), 'hex'))
    OR (COALESCE(rc.code_hash, '') = '' AND rc.code = trim(po.recharge_code))
  )
WHERE rc.used_by = $1 AND rc.id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return fmt.Errorf("resolve balance history payment source: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var paymentType string
		if err := rows.Scan(&id, &paymentType); err != nil {
			return err
		}
		paymentType = strings.ToLower(strings.TrimSpace(paymentType))
		if paymentType == "" {
			paymentType = "payment"
		}
		if item := byID[id]; item != nil {
			if item.PaymentType != "" && item.PaymentType != paymentType {
				item.PaymentType = "payment"
			} else {
				item.PaymentType = paymentType
			}
		}
	}
	return rows.Err()
}
