package imposter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRetainBankErrorBody(t *testing.T) {
	payment := paymentRequest{CardNumber: "2222405343240020", CVV: "012"}
	for _, tc := range []struct{ name, body, want string }{
		{"unchanged diagnostic", `{"error_message":"issuer unavailable"}`, `{"error_message":"issuer unavailable"}`},
		{"unrelated number", `{"error_message":"issuer error 1200"}`, `{"error_message":"issuer error 1200"}`},
		{"formatted card", `{"error_message":"invalid card 2222-4053-4324-0020"}`, ""},
		{"card separated by tabs", "invalid card 2222\t4053\t4324\t0020", ""},
		{"card separated by escaped whitespace", `{"error_message":"invalid card 2222\t4053\u00a04324\n0020"}`, ""},
		{"escaped CVV", `{"error_message":"invalid security code \u003012"}`, ""},
		{"numeric CVV in diagnostic", `{"error_message":"invalid security code: 12"}`, ""},
		{"typed numeric CVV field", `{"security code":99}`, ""},
		{"escaped CVV field", `{"\u0063vv":12}`, ""},
		{"plain text echo", `invalid card 2222405343240020 and code 012`, ""},
		{"size limit", strings.Repeat("x", maxResponseBytes+1), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, payment.retainErrorBody([]byte(tc.body)))
		})
	}
}

func TestAuthorizeKeepsOnlyStatusWhenErrorBodyIsIncomplete(t *testing.T) {
	bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "200")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error_message":"invalid card 222240534324`)
	}))
	t.Cleanup(bankServer.Close)

	client := NewClient(bankServer.URL, time.Second)
	_, failure := client.Authorize(context.Background(), bank.PaymentRequest{CardNumber: "2222405343240020", CVV: "012"})
	require.NotNil(t, failure)
	assert.Equal(t, http.StatusBadRequest, failure.Diagnostic.HTTPStatus)
	assert.Empty(t, failure.Diagnostic.Body)
}
