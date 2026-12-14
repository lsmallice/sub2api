package repository

import (
	"crypto/sha256"
	"database/sql/driver"
	"encoding/hex"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"modernc.org/sqlite"
)

// Exercise the production query in enttest with PostgreSQL's built-in hashing
// functions supplied to SQLite. No extension is required on PostgreSQL.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("convert_to", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		return []byte(args[0].(string)), nil
	})
	sqlite.MustRegisterDeterministicScalarFunction("sha256", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		hash := sha256.Sum256(args[0].([]byte))
		return hash[:], nil
	})
	sqlite.MustRegisterDeterministicScalarFunction("encode", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		return hex.EncodeToString(args[0].([]byte)), nil
	})
}

func TestHistoryPaymentSourceMatchesExactOwnedOrders(t *testing.T) {
	repo, client := newRedeemCodePaymentBalanceRepo(t)
	ctx := t.Context()
	u, err := service.CreateUserSQL(ctx, client, &service.User{Email: "source@example.com", PasswordHash: "test"})
	require.NoError(t, err)
	other, err := service.CreateUserSQL(ctx, client, &service.User{Email: "other@example.com", PasswordHash: "test"})
	require.NoError(t, err)
	cases := []struct {
		name, typ, payment, want string
		plaintext, crossUser     bool
	}{
		{"PAY-legacy", "balance", "alipay", "alipay", true, false},
		{"PAY-old-hashed", "balance", "alipay", "alipay", false, false},
		{"PAY-new-hashed", "payment_balance", "alipay", "alipay", false, false},
		{"PAY-wechat", "balance", "wxpay", "wxpay", false, false},
		{"crypto-native", "payment_balance", "crypto", "crypto", false, false},
		{"PAY-real-redeem", "balance", "", "", false, false},
		{"PAY-other-user", "balance", "alipay", "", false, true},
		{"PAY-unknown-channel", "balance", "future-provider", "future-provider", false, false},
		{"PAY-unlinked-new", "payment_balance", "", "", false, false},
	}
	wants := map[int64]string{}
	for _, tc := range cases {
		var code, hash, prefix any
		if tc.plaintext {
			code = tc.name
		} else {
			hash, prefix = service.HashRedeemCode(tc.name), service.RedeemCodePrefixFromPlaintext(tc.name)
		}
		var id int64
		require.NoError(t, scanSingleRow(ctx, client, `INSERT INTO redeem_codes
			(code, code_hash, code_prefix, type, value, used_by, used_at, status, created_at)
			VALUES ($1, $2, $3, $4, 100, $5, $6, $7, $6) RETURNING id`,
			[]any{code, hash, prefix, tc.typ, u.ID, time.Now(), service.StatusUsed}, &id))
		wants[id] = tc.want
		if tc.payment == "" {
			continue
		}
		owner := u.ID
		if tc.crossUser {
			owner = other.ID
		}
		_, err = service.CreatePaymentOrder(ctx, client, &service.PaymentOrder{
			UserID: owner, UserEmail: "source@example.com", UserName: "source",
			Amount: 100, PayAmount: 102, RechargeCode: tc.name, OutTradeNo: tc.name,
			PaymentType: tc.payment, PaymentTradeNo: tc.name, OrderType: "balance", Status: "COMPLETED",
			ExpiresAt: time.Now(), ClientIP: "127.0.0.1", SrcHost: "example.com",
		})
		require.NoError(t, err)
	}
	items, page, err := repo.ListByUserPaginated(ctx, u.ID, pagination.PaginationParams{Page: 1, PageSize: 20}, "balance")
	require.NoError(t, err)
	require.EqualValues(t, len(cases), page.Total)
	require.Len(t, items, len(cases))
	for _, item := range items {
		require.Equal(t, wants[item.ID], item.PaymentType, "record %d", item.ID)
	}
	latest, err := repo.ListByUser(ctx, u.ID, 3)
	require.NoError(t, err)
	require.Len(t, latest, 3)
	for _, item := range latest {
		require.Equal(t, wants[item.ID], item.PaymentType)
	}
}
