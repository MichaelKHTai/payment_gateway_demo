package bank

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRetainBankErrorBody(t *testing.T) {
	payment := PaymentRequest{CardNumber: "2222405343240020", CVV: "012"}
	for _, tc := range []struct{ name, body, want string }{
		{"unchanged diagnostic", `{"error_message":"issuer unavailable"}`, `{"error_message":"issuer unavailable"}`},
		{"formatted card", `{"error_message":"invalid card 2222-4053-4324-0020"}`, ""},
		{"escaped CVV", `{"error_message":"invalid security code \u003012"}`, ""},
		{"escaped CVV field", `{"\u0063vv":12}`, ""},
		{"plain text echo", `invalid card 2222405343240020 and code 012`, ""},
		{"size limit", strings.Repeat("x", maxResponseBytes+1), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, payment.retainErrorBody([]byte(tc.body)))
		})
	}
}
