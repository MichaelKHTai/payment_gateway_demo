package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank/imposter"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/handlers"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const uuidV4Pattern = `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`

type imposterPaymentRequest struct {
	ReferenceID string `json:"reference_id"`
	CardNumber  string `json:"card_number"`
	ExpiryDate  string `json:"expiry_date"`
	Currency    string `json:"currency"`
	Amount      int    `json:"amount"`
	CVV         string `json:"cvv"`
}

type trackedPayments struct {
	*repository.PaymentsRepository
	started atomic.Int32
	saved   atomic.Int32
}

func (s *trackedPayments) SaveSubmission(submission models.PaymentSubmission) {
	s.PaymentsRepository.SaveSubmission(submission)
	if submission.Payment.PaymentStatus == "" {
		s.started.Add(1)
	}
	if submission.Confirmed {
		s.saved.Add(1)
	}
}

func TestPaymentProcessingAndRetrieval(t *testing.T) {
	expiryYear := time.Now().UTC().Year() + 1
	store := &trackedPayments{PaymentsRepository: repository.NewPaymentsRepository()}
	var references sync.Map
	bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/payments", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		var request imposterPaymentRequest
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Regexp(t, uuidV4Pattern, request.ReferenceID)
		_, seen := references.LoadOrStore(request.ReferenceID, request.CardNumber)
		assert.False(t, seen, "each new submission uses a distinct payment ID")
		if submission := store.GetSubmission(request.ReferenceID); assert.NotNil(t, submission, "record must exist before the bank call") {
			assert.Equal(t, request.ReferenceID, submission.Payment.Id)
			assert.Equal(t, imposter.ID, submission.ProviderID)
			assert.False(t, submission.Confirmed)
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
	gateway := newImposterTestAPI(t, store, bankServer.URL+"/payments", 2*time.Second)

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
				require.Regexp(t, uuidV4Pattern, payment.Id)
				bankCard, reported := references.Load(payment.Id)
				assert.True(t, reported, "the bank reference must equal the payment ID")
				assert.Equal(t, tc.card, bankCard)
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
				assert.NotContains(t, fields, "reference_id")

				get := httptest.NewRecorder()
				gateway.router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/payments/"+payment.Id, nil))
				require.Equal(t, http.StatusOK, get.Code)
				assert.JSONEq(t, post.Body.String(), get.Body.String())
			})
		}
	})
	assert.EqualValues(t, 3, store.saved.Load())
	assert.EqualValues(t, 3, store.started.Load())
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
	gateway := newImposterTestAPI(t, store, bankServer.URL+"/payments", 2*time.Second)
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
		{"non-ASCII currency", "currency", "éA"},
		{"currency with digit", "currency", "GB1"},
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
	assert.Zero(t, store.started.Load())
	assert.Zero(t, store.saved.Load())
}

func TestBankFailureDoesNotCreatePayment(t *testing.T) {
	for _, tc := range []struct {
		name           string
		bankStatus     int
		bankBody       string
		merchantStatus int
		paymentStatus  string
		attempts       int32
	}{
		{"unavailable", 503, `{}`, 503, models.StatusDeclined, 4},
		{"bank expiry error", 400, `{"error_message":"expired at issuer","card_number":"2222405343240020","cvv":12}`, 400, models.StatusDeclined, 1},
		{"bank diagnostic with card data", 400, `{"error_message":"invalid card 2222\t4053\t4324\t0020 and security code 12"}`, 400, models.StatusDeclined, 1},
		{"bank not found", 404, `{"error_message":"bank details"}`, 404, models.StatusDeclined, 1},
		{"bank internal error", 500, `{}`, 500, models.StatusDeclined, 1},
		{"redirect", 307, `{}`, 502, models.StatusDeclined, 1},
		{"malformed", 200, `{"authorized":true} {}`, 502, models.StatusDeclined, 1},
		{"missing decision", 200, `{}`, 502, models.StatusDeclined, 1},
		{"null decision", 200, `{"authorized":null}`, 502, models.StatusDeclined, 1},
		{"invalid decision type", 200, `{"authorized":"true"}`, 502, models.StatusDeclined, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			var reference atomic.Value
			bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payment imposterPaymentRequest
				if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&payment)) {
					return
				}
				if calls.Add(1) == 1 {
					reference.Store(payment.ReferenceID)
				} else {
					assert.Equal(t, reference.Load(), payment.ReferenceID)
				}
				w.Header().Set("Location", "/redirected")
				w.WriteHeader(tc.bankStatus)
				fmt.Fprint(w, tc.bankBody)
			}))
			t.Cleanup(bankServer.Close)
			store := &trackedPayments{PaymentsRepository: repository.NewPaymentsRepository()}
			gateway := newImposterTestAPI(t, store, bankServer.URL+"/payments", 2*time.Second)
			response := httptest.NewRecorder()
			gateway.router.ServeHTTP(response, bankTestRequest())
			require.Equal(t, tc.merchantStatus, response.Code, response.Body.String())
			var fields map[string]string
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &fields))
			assert.Len(t, fields, 2)
			assert.Equal(t, tc.paymentStatus, fields["payment_status"])
			assert.NotEmpty(t, fields["message"])
			assert.NotContains(t, response.Body.String(), "bank details")
			assert.NotContains(t, response.Body.String(), "expired at issuer")
			assert.Equal(t, tc.attempts, calls.Load())
			assert.Zero(t, store.saved.Load())
			paymentID, ok := reference.Load().(string)
			require.True(t, ok)
			record := store.GetSubmission(paymentID)
			require.NotNil(t, record)
			assert.Equal(t, tc.paymentStatus, record.Payment.PaymentStatus)
			assert.Equal(t, paymentID, record.Payment.Id)
			assert.False(t, record.Confirmed)
			require.Len(t, record.BankErrors, int(tc.attempts))
			for _, bankError := range record.BankErrors {
				assert.Equal(t, tc.bankStatus, bankError.HTTPStatus)
				if tc.bankStatus == http.StatusBadRequest {
					assert.Empty(t, bankError.Body)
				} else {
					assert.Equal(t, tc.bankBody, bankError.Body)
				}
			}
			get := httptest.NewRecorder()
			gateway.router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/payments/"+paymentID, nil))
			assert.Equal(t, http.StatusNotFound, get.Code)
		})
	}
}

func TestBankClientTimeoutRetries(t *testing.T) {
	var calls atomic.Int32
	bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		fmt.Fprint(w, `{"authorized":true}`)
	}))
	t.Cleanup(bankServer.Close)
	store := &trackedPayments{PaymentsRepository: repository.NewPaymentsRepository()}
	gateway := newImposterTestAPI(t, store, bankServer.URL, 150*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	response := httptest.NewRecorder()
	gateway.router.ServeHTTP(response, bankTestRequest().WithContext(ctx))
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	assert.EqualValues(t, 2, calls.Load())
}

func TestGatewayBankRequestSetupFailureIsRejected(t *testing.T) {
	for _, endpoint := range []string{"http://%", "/payments"} {
		t.Run(endpoint, func(t *testing.T) {
			store := &trackedPayments{PaymentsRepository: repository.NewPaymentsRepository()}
			gateway := newImposterTestAPI(t, store, endpoint, time.Second)
			response := httptest.NewRecorder()
			gateway.router.ServeHTTP(response, bankTestRequest())

			require.Equal(t, http.StatusInternalServerError, response.Code)
			assert.JSONEq(t, `{"payment_status":"Rejected","message":"Could not process payment"}`, response.Body.String())
			assert.Zero(t, store.saved.Load())
		})
	}
}

func bankTestRequest() *http.Request {
	year := time.Now().UTC().Year() + 1
	body := fmt.Sprintf(`{"card_number":"2222405343240020","expiry_month":12,"expiry_year":%d,"currency":"GBP","amount":100,"cvv":"012"}`, year)
	return httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(body))
}

func newImposterTestAPI(t *testing.T, store *trackedPayments, url string, timeout time.Duration) *Api {
	t.Helper()
	var providers bank.Registry
	require.NoError(t, providers.Register(imposter.ID, imposter.NewClient(url, timeout)))
	return newAPI(handlers.NewPaymentsHandler(store, providers, selectProvider))
}
