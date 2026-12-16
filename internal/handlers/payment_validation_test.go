package handlers

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/stretchr/testify/assert"
)

func TestValidatePaymentExpiryUsesUTC(t *testing.T) {
	var request models.PostPaymentRequest
	err := json.Unmarshal([]byte(`{"card_number":"00000000000001","expiry_month":12,"expiry_year":2030,"currency":"GBP","amount":0,"cvv":"012"}`), &request)
	if err != nil {
		t.Fatal(err)
	}
	zone := time.FixedZone("UTC-05", -5*60*60)
	lastMinute := time.Date(2030, time.December, 31, 18, 59, 0, 0, zone)
	reason, message := validatePayment(request, lastMinute)
	assert.Empty(t, reason)
	assert.Empty(t, message)
	reason, message = validatePayment(request, lastMinute.Add(time.Minute))
	assert.Equal(t, "card_expired", reason)
	assert.Equal(t, "card has expired", message)
}

func TestValidatePaymentFields(t *testing.T) {
	now := time.Date(2030, time.June, 15, 0, 0, 0, 0, time.UTC)
	valid := models.PostPaymentRequest{
		CardNumber:  new("00000000000001"),
		ExpiryMonth: new(6),
		ExpiryYear:  new(2030),
		Currency:    new("gBp"),
		Amount:      new(0),
		CVV:         new("012"),
	}

	for _, tc := range []struct {
		name   string
		change func(*models.PostPaymentRequest)
		reason string
	}{
		{"short card number", func(r *models.PostPaymentRequest) { r.CardNumber = new("0000000000001") }, "invalid_card_number"},
		{"long card number", func(r *models.PostPaymentRequest) { r.CardNumber = new("00000000000000000000") }, "invalid_card_number"},
		{"non-ASCII card number", func(r *models.PostPaymentRequest) { r.CardNumber = new("0000000000000١") }, "invalid_card_number"},
		{"missing expiry month", func(r *models.PostPaymentRequest) { r.ExpiryMonth = nil }, "invalid_expiry_month"},
		{"expiry month out of range", func(r *models.PostPaymentRequest) { r.ExpiryMonth = new(13) }, "invalid_expiry_month"},
		{"missing expiry year", func(r *models.PostPaymentRequest) { r.ExpiryYear = nil }, "missing_expiry_year"},
		{"expired in previous month", func(r *models.PostPaymentRequest) { r.ExpiryMonth = new(5) }, "card_expired"},
		{"expired in previous year", func(r *models.PostPaymentRequest) { r.ExpiryYear = new(2029) }, "card_expired"},
		{"missing currency", func(r *models.PostPaymentRequest) { r.Currency = nil }, "invalid_currency"},
		{"currency with a digit", func(r *models.PostPaymentRequest) { r.Currency = new("GB1") }, "invalid_currency"},
		{"short currency", func(r *models.PostPaymentRequest) { r.Currency = new("GB") }, "invalid_currency"},
		{"missing amount", func(r *models.PostPaymentRequest) { r.Amount = nil }, "invalid_amount"},
		{"negative amount", func(r *models.PostPaymentRequest) { r.Amount = new(-1) }, "invalid_amount"},
		{"missing CVV", func(r *models.PostPaymentRequest) { r.CVV = nil }, "invalid_cvv"},
		{"long CVV", func(r *models.PostPaymentRequest) { r.CVV = new("01234") }, "invalid_cvv"},
		{"CVV with a letter", func(r *models.PostPaymentRequest) { r.CVV = new("01x") }, "invalid_cvv"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := valid
			tc.change(&request)
			reason, message := validatePayment(request, now)
			assert.Equal(t, tc.reason, reason)
			assert.NotEmpty(t, message)
		})
	}

	t.Run("zero amount with current expiry month", func(t *testing.T) {
		reason, message := validatePayment(valid, now)
		assert.Empty(t, reason)
		assert.Empty(t, message)
	})
	t.Run("maximum card number and CVV lengths", func(t *testing.T) {
		request := valid
		request.CardNumber = new("0000000000000000001")
		request.CVV = new("0123")
		reason, message := validatePayment(request, now)
		assert.Empty(t, reason)
		assert.Empty(t, message)
	})
}

func TestUnsupportedCurrencyMessage(t *testing.T) {
	for _, tc := range []struct {
		name       string
		currencies []string
		want       string
	}{
		{"none", nil, "currency is unsupported by the selected provider"},
		{"one", []string{"GBP"}, "currency must be GBP"},
		{"two", []string{"GBP", "USD"}, "currency must be GBP or USD"},
		{"three", []string{"GBP", "USD", "EUR"}, "currency must be GBP, USD, or EUR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, unsupportedCurrencyMessage(tc.currencies))
		})
	}
}
