package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/repository"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
)

func TestGetPaymentHandler(t *testing.T) {
	payment := models.PostPaymentResponse{
		Id:                 "test-id",
		PaymentStatus:      models.StatusAuthorized,
		Type:               models.PaymentTypePayment,
		CardNumberLastFour: "1234",
		ExpiryMonth:        10,
		ExpiryYear:         2035,
		Currency:           "GBP",
		Amount:             100,
	}
	ps := repository.NewPaymentsRepository()
	ps.AddPayment(payment)

	payments := NewPaymentsHandler(ps, bank.Registry{}, nil, nil, nil)

	r := chi.NewRouter()
	r.Get("/api/payments/{id}", payments.GetHandler())

	t.Run("PaymentFound", func(t *testing.T) {
		// Create a new HTTP request for testing
		req, _ := http.NewRequest("GET", "/api/payments/test-id", nil)

		// Create a new HTTP request recorder for recording the response
		w := httptest.NewRecorder()

		r.ServeHTTP(w, req)

		// Check the body is not nil
		assert.NotNil(t, w.Body)

		// Check the HTTP status code in the response
		if status := w.Code; status != http.StatusOK {
			t.Errorf("handler returned wrong status code: got %v want %v",
				status, http.StatusOK)
		}
	})
	t.Run("PaymentNotFound", func(t *testing.T) {
		// Create a new HTTP request for testing with a non-existing payment ID
		req, _ := http.NewRequest("GET", "/api/payments/NonExistingID", nil)

		// Create a new HTTP request recorder for recording the response
		w := httptest.NewRecorder()

		r.ServeHTTP(w, req)

		// Check the HTTP status code in the response
		assert.Equal(t, http.StatusNotFound, w.Code)
	})
}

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
