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
	u, err := client.User.Create().SetEmail("source@example.com").SetPasswordHash("test").Save(ctx)
	require.NoError(t, err)
	other, err := client.User.Create().SetEmail("other@example.com").SetPasswordHash("test").Save(ctx)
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
		create := client.RedeemCode.Create().SetType(tc.typ).SetValue(100).
			SetUsedBy(u.ID).SetUsedAt(time.Now()).SetStatus(service.StatusUsed)
		if tc.plaintext {
			create.SetCode(tc.name)
		} else {
			create.SetCodeHash(service.HashRedeemCode(tc.name)).SetCodePrefix(service.RedeemCodePrefixFromPlaintext(tc.name))
		}
		record, err := create.Save(ctx)
		require.NoError(t, err)
		wants[record.ID] = tc.want
		if tc.payment == "" {
			continue
		}
		owner := u.ID
		if tc.crossUser {
			owner = other.ID
		}
		_, err = client.PaymentOrder.Create().SetUserID(owner).SetUserEmail("source@example.com").SetUserName("source").
			SetAmount(100).SetPayAmount(102).SetRechargeCode(tc.name).SetOutTradeNo(tc.name).
			SetPaymentType(tc.payment).SetPaymentTradeNo(tc.name).SetOrderType("balance").SetStatus("COMPLETED").
			SetExpiresAt(time.Now()).SetClientIP("127.0.0.1").SetSrcHost("example.com").Save(ctx)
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
