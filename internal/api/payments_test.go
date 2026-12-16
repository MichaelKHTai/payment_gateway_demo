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
				request := fmt.Sprintf(`{"merchant_id":"merchant","request_key":%q,"card_number":%q,"expiry_month":10,"expiry_year":%d,"currency":%q,"amount":%d,"cvv":"012"}`, tc.name, tc.card, expiryYear, tc.currency, tc.amount)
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
		"merchant_id": "merchant", "request_key": "corrected-payment",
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
		{"blank merchant ID", "merchant_id", " \t"},
		{"blank request key", "request_key", ""},
		{"null merchant ID", "merchant_id", nil},
		{"numeric request key", "request_key", 123},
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

	corrected := httptest.NewRecorder()
	gateway.router.ServeHTTP(corrected, bankTestRequest("merchant", "corrected-payment"))
	require.Equal(t, http.StatusCreated, corrected.Code, corrected.Body.String())
	assert.EqualValues(t, 1, calls.Load())
}

func TestBankFailureDoesNotCreatePayment(t *testing.T) {
	const noDecision = "Could not obtain a bank decision"
	const authFailure = "The gateway could not authenticate with the bank"
	for _, tc := range []struct {
		name       string
		bankStatus int
		bankBody   string
		message    string
		attempts   int32
	}{
		{"unavailable", 503, `{}`, "The bank is temporarily unavailable", 4},
		{"bank expiry error", 400, `{"error_message":"expired at issuer","card_number":"2222405343240020","cvv":12}`, noDecision, 1},
		{"bank diagnostic with card data", 400, `{"error_message":"invalid card 2222\t4053\t4324\t0020 and security code 12"}`, noDecision, 1},
		{"bank unauthorized", 401, `{"error_message":"invalid token"}`, authFailure, 1},
		{"bank forbidden", 403, `{"error_message":"insufficient permission"}`, authFailure, 1},
		{"bank not found", 404, `{"error_message":"bank details"}`, noDecision, 1},
		{"bank internal error", 500, `{}`, noDecision, 1},
		{"redirect", 307, `{}`, noDecision, 1},
		{"malformed", 200, `{"authorized":true} {}`, noDecision, 1},
		{"missing decision", 200, `{}`, noDecision, 1},
		{"null decision", 200, `{"authorized":null}`, noDecision, 1},
		{"invalid decision type", 200, `{"authorized":"true"}`, noDecision, 1},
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
			gateway.router.ServeHTTP(response, bankTestRequest("merchant", "unresolved-payment"))
			require.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
			var fields map[string]string
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &fields))
			assert.Equal(t, map[string]string{"message": tc.message}, fields)
			assert.Equal(t, tc.attempts, calls.Load())
			assert.Zero(t, store.saved.Load())
			paymentID, ok := reference.Load().(string)
			require.True(t, ok)
			record := store.GetSubmission(paymentID)
			require.NotNil(t, record)
			assert.Empty(t, record.Payment.PaymentStatus)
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
			retry := httptest.NewRecorder()
			gateway.router.ServeHTTP(retry, bankTestRequest("merchant", "unresolved-payment"))
			require.Equal(t, http.StatusConflict, retry.Code)
			assert.JSONEq(t, fmt.Sprintf(`{"message":"Duplicate payment request","id":%q}`, paymentID), retry.Body.String())
			assert.Equal(t, tc.attempts, calls.Load())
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
	gateway.router.ServeHTTP(response, bankTestRequest("merchant", "timeout-payment").WithContext(ctx))
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	assert.EqualValues(t, 2, calls.Load())
}

func TestGatewayBankRequestSetupFailure(t *testing.T) {
	for _, endpoint := range []string{"http://%", "/payments"} {
		t.Run(endpoint, func(t *testing.T) {
			store := &trackedPayments{PaymentsRepository: repository.NewPaymentsRepository()}
			gateway := newImposterTestAPI(t, store, endpoint, time.Second)
			response := httptest.NewRecorder()
			gateway.router.ServeHTTP(response, bankTestRequest("merchant", "setup-failure"))

			require.Equal(t, http.StatusInternalServerError, response.Code)
			assert.JSONEq(t, `{"message":"Could not prepare the payment request"}`, response.Body.String())
			assert.Zero(t, store.saved.Load())
		})
	}
}

func bankTestRequest(merchantID, requestKey string) *http.Request {
	year := time.Now().UTC().Year() + 1
	body := fmt.Sprintf(`{"merchant_id":%q,"request_key":%q,"card_number":"2222405343240020","expiry_month":12,"expiry_year":%d,"currency":"GBP","amount":100,"cvv":"012"}`, merchantID, requestKey, year)
	return httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(body))
}

func newImposterTestAPI(t *testing.T, store *trackedPayments, url string, timeout time.Duration) *Api {
	t.Helper()
	var providers bank.Registry
	require.NoError(t, providers.Register(imposter.ID, imposter.NewClient(url, timeout)))
	counters := newPaymentCounters()
	return newAPI(handlers.NewPaymentsHandler(store, repository.NewRequestsRepository(), providers, selectProvider, counters, nil), counters, nil)
}
