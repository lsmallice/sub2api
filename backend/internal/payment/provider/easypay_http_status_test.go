package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"github.com/stretchr/testify/require"
)

func TestEasyPayCreateRejectsHTTPFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"forbidden_html", http.StatusForbidden, "<html>403 Forbidden private-gateway-detail</html>"},
		{"unavailable_html", http.StatusServiceUnavailable, "<html>private-gateway-detail</html>"},
		{"error_status_with_success_json", http.StatusBadGateway, `{"code":1,"trade_no":"unexpected","payurl":"https://pay.example.test/private-gateway-detail"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "/mapi.php", r.URL.Path)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			provider, err := newEasyPayWithPolicy("fixture", map[string]string{
				"pid": "1000", "pkey": "fixture-secret", "apiBase": server.URL,
				"notifyUrl": "https://merchant.example.test/notify", "returnUrl": "https://merchant.example.test/return",
			}, urlvalidator.OutboundPolicy{AllowPrivate: true, AllowInsecureHTTP: true})
			require.NoError(t, err)
			result, err := provider.CreatePayment(context.Background(), payment.CreatePaymentRequest{
				OrderID: "fixture-order", Amount: "10.20", PaymentType: "usdt_bep20",
			})
			require.ErrorContains(t, err, fmt.Sprintf("HTTP %d", tc.status))
			require.NotContains(t, err.Error(), "private-gateway-detail")
			require.NotContains(t, err.Error(), "fixture-secret")
			require.Nil(t, result)
		})
	}
}
