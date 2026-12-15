package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/handlers"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type trackedPayments struct {
	*repository.PaymentsRepository
	saved atomic.Int32
}

func (s *trackedPayments) AddPayment(payment models.PostPaymentResponse) {
	s.PaymentsRepository.AddPayment(payment)
	s.saved.Add(1)
}

func TestPaymentProcessingAndRetrieval(t *testing.T) {
	expiryYear := time.Now().UTC().Year() + 1
	bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/payments", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		var request bank.PaymentRequest
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Equal(t, fmt.Sprintf("10/%d", expiryYear), request.ExpiryDate)
		assert.Equal(t, "012", request.CVV)
		switch request.CardNumber {
		case "2222405343240021":
			assert.Equal(t, 100, request.Amount)
			assert.Equal(t, "GBP", request.Currency)
			fmt.Fprint(w, `{"authorized":true,"authorization_code":"bank-id"}`)
		case "2222405343240022":
			assert.Equal(t, 100, request.Amount)
			assert.Equal(t, "USD", request.Currency)
			fmt.Fprint(w, `{"authorized":false}`)
		case "2222405343240023":
			assert.Zero(t, request.Amount)
			assert.Equal(t, "EUR", request.Currency)
			fmt.Fprint(w, `{"authorized":true}`)
		default:
			t.Error("unexpected card sent to the bank")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(bankServer.Close)
	store := &trackedPayments{PaymentsRepository: repository.NewPaymentsRepository()}
	gateway := newAPI(handlers.NewPaymentsHandler(store, bank.NewClient(bankServer.URL+"/payments", 2*time.Second)))

	t.Run("round trips", func(t *testing.T) {
		for _, tc := range []struct {
			name, card, currency, normalizedCurrency, status string
			amount                                           int
			paymentType                                      models.PaymentType
		}{
			{"authorized", "2222405343240021", "gbp", "GBP", models.StatusAuthorized, 100, models.PaymentTypePayment},
			{"declined", "2222405343240022", "uSd", "USD", models.StatusDeclined, 100, models.PaymentTypePayment},
			{"verification", "2222405343240023", "EUR", "EUR", models.StatusAuthorized, 0, models.PaymentTypeVerification},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				request := fmt.Sprintf(`{"card_number":%q,"expiry_month":10,"expiry_year":%d,"currency":%q,"amount":%d,"cvv":"012"}`, tc.card, expiryYear, tc.currency, tc.amount)
				post := httptest.NewRecorder()
				gateway.router.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(request)))
				require.Equal(t, http.StatusCreated, post.Code, post.Body.String())
				var payment models.PostPaymentResponse
				require.NoError(t, json.Unmarshal(post.Body.Bytes(), &payment))
				require.NotEmpty(t, payment.Id)
				assert.Equal(t, models.PostPaymentResponse{
					Id: payment.Id, PaymentStatus: tc.status, Type: tc.paymentType,
					CardNumberLastFour: tc.card[len(tc.card)-4:], ExpiryMonth: 10, ExpiryYear: expiryYear,
					Currency: tc.normalizedCurrency, Amount: tc.amount,
				}, payment)
				var fields map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(post.Body.Bytes(), &fields))
				assert.Len(t, fields, 8)
				assert.NotContains(t, fields, "card_number")
				assert.NotContains(t, fields, "cvv")
				assert.NotContains(t, fields, "authorization_code")

				get := httptest.NewRecorder()
				gateway.router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/payments/"+payment.Id, nil))
				require.Equal(t, http.StatusOK, get.Code)
				assert.JSONEq(t, post.Body.String(), get.Body.String())
			})
		}
	})
	assert.EqualValues(t, 3, store.saved.Load())
	get := httptest.NewRecorder()
	gateway.router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/payments/unknown", nil))
	assert.Equal(t, http.StatusNotFound, get.Code)
}

func TestInvalidPaymentsAreRejectedBeforeBankOrStorage(t *testing.T) {
	var calls atomic.Int32
	bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"authorized":true}`)
	}))
	t.Cleanup(bankServer.Close)
	store := &trackedPayments{PaymentsRepository: repository.NewPaymentsRepository()}
	gateway := newAPI(handlers.NewPaymentsHandler(store, bank.NewClient(bankServer.URL+"/payments", 2*time.Second)))
	now := time.Now().UTC()
	previousMonth := now.AddDate(0, 0, -now.Day())
	valid := map[string]any{
		"card_number": "2222405343240021", "expiry_month": int(previousMonth.Month()),
		"expiry_year": previousMonth.Year() + 1, "currency": "GBP", "amount": 100, "cvv": "012",
	}

	reject := func(t *testing.T, body []byte) {
		t.Helper()
		response := httptest.NewRecorder()
		gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(string(body))))
		require.Equal(t, http.StatusBadRequest, response.Code)
		var rejection models.RejectedPaymentResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &rejection))
		assert.Equal(t, models.StatusRejected, rejection.PaymentStatus)
		assert.NotEmpty(t, rejection.Message)
	}
	for name := range valid {
		t.Run("missing "+name, func(t *testing.T) {
			request := make(map[string]any, len(valid)-1)
			for field, value := range valid {
				if field != name {
					request[field] = value
				}
			}
			body, err := json.Marshal(request)
			require.NoError(t, err)
			reject(t, body)
		})
	}
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"past expiry", "expiry_year", previousMonth.Year()},
		{"invalid month", "expiry_month", 13},
		{"numeric card number", "card_number", 2222405343240021},
		{"non-ASCII card number", "card_number", "22224053432400١"},
		{"numeric CVV", "cvv", 123},
		{"non-digit CVV", "cvv", "A12"},
		{"unsupported currency", "currency", "CAD"},
		{"null amount", "amount", nil},
		{"negative amount", "amount", -1},
		{"fractional amount", "amount", 1.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := make(map[string]any, len(valid))
			for field, value := range valid {
				request[field] = value
			}
			request[tc.field] = tc.value
			body, err := json.Marshal(request)
			require.NoError(t, err)
			reject(t, body)
		})
	}
	t.Run("malformed JSON", func(t *testing.T) { reject(t, []byte(`{"card_number":`)) })
	t.Run("trailing JSON", func(t *testing.T) {
		body, err := json.Marshal(valid)
		require.NoError(t, err)
		reject(t, append(body, []byte(` {}`)...))
	})
	assert.Zero(t, calls.Load())
	assert.Zero(t, store.saved.Load())
}

func TestBankFailureDoesNotCreatePayment(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		responseBody string
	}{
		{"unavailable", http.StatusServiceUnavailable, `{}`},
		{"bank expiry rejection", http.StatusBadRequest, `{"error_message":"expired at issuer"}`},
		{"redirect", http.StatusTemporaryRedirect, `{}`},
		{"timeout", 0, ""},
		{"malformed", http.StatusOK, `{"authorized":true} {}`},
		{"missing decision", http.StatusOK, `{}`},
		{"null decision", http.StatusOK, `{"authorized":null}`},
		{"invalid decision type", http.StatusOK, `{"authorized":"true"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) > 1 {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tc.status == 0 {
					_, _ = io.Copy(io.Discard, r.Body)
					select {
					case <-r.Context().Done():
					case <-time.After(2 * time.Second):
					}
					return
				}
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.responseBody)
			}))
			t.Cleanup(bankServer.Close)
			timeout := 2 * time.Second
			if tc.status == 0 {
				timeout = 150 * time.Millisecond
			}
			store := &trackedPayments{PaymentsRepository: repository.NewPaymentsRepository()}
			gateway := newAPI(handlers.NewPaymentsHandler(store, bank.NewClient(bankServer.URL+"/payments", timeout)))
			now := time.Now().UTC()
			body := fmt.Sprintf(`{"card_number":"2222405343240020","expiry_month":%d,"expiry_year":%d,"currency":"GBP","amount":100,"cvv":"012"}`, int(now.Month()), now.Year())
			response := httptest.NewRecorder()
			gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(body)))
			require.Equal(t, http.StatusBadGateway, response.Code, response.Body.String())
			assert.JSONEq(t, `{"message":"Could not obtain a bank decision"}`, response.Body.String())
			assert.EqualValues(t, 1, calls.Load())
			assert.Zero(t, store.saved.Load())
		})
	}
}
