package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank/imposter"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordedPaymentCounters struct {
	requests []string
	outcomes []paymentOutcome
}

func (c *recordedPaymentCounters) RecordRequest(route string) {
	c.requests = append(c.requests, route)
}

func (c *recordedPaymentCounters) RecordOutcome(_, outcome, source, reason string) {
	c.outcomes = append(c.outcomes, paymentOutcome{outcome, source, reason})
}

type testPaymentBank struct {
	bank.Provider
	authorize func(context.Context, bank.PaymentRequest) (bool, *bank.AuthorizationFailure)
	lookup    func(context.Context, string) (bank.LookupStatus, error)
}

func (b testPaymentBank) Authorize(ctx context.Context, payment bank.PaymentRequest) (bool, *bank.AuthorizationFailure) {
	return b.authorize(ctx, payment)
}

func (b testPaymentBank) LookupPayment(ctx context.Context, referenceID string) (bank.LookupStatus, error) {
	return b.lookup(ctx, referenceID)
}

func TestBankRetryAndLookup(t *testing.T) {
	for _, tc := range []struct {
		name          string
		posts         []int
		finalLookup   bank.LookupStatus
		lookupErr     error
		events        string
		responseCode  int
		paymentStatus string
	}{
		{"bank request timeout", []int{408, 408, 408, 408}, bank.LookupNotFound, nil, "POST 2s POST 4s POST 8s POST", 503, ""},
		{"rate limited", []int{429, 429, 429, 429}, bank.LookupNotFound, nil, "POST 2s POST 4s POST 8s POST", 503, ""},
		{"bank client timeout", []int{0, 0, 0, 0}, bank.LookupNotFound, nil, "POST 2s POST 4s POST 8s POST", 503, ""},
		{"mixed retry paths", []int{429, 503, 429, 200}, bank.LookupNotFound, nil, "POST 2s POST LOOKUP POST 8s POST", 201, models.StatusAuthorized},
		{"mixed terminal bank status", []int{429, 503, 408, 504}, bank.LookupNotFound, nil, "POST 2s POST LOOKUP POST 8s POST LOOKUP", 503, ""},
		{"lookup after last POST", []int{502, 503, 504, 503}, bank.LookupNotFound, nil, "POST LOOKUP POST LOOKUP POST LOOKUP POST LOOKUP", 503, ""},
		{"confirmed on final lookup", []int{502, 503, 504, 503}, bank.LookupAuthorized, nil, "POST LOOKUP POST LOOKUP POST LOOKUP POST LOOKUP", 201, models.StatusAuthorized},
		{"confirmed bank decline", []int{504}, bank.LookupDeclined, nil, "POST LOOKUP", 201, models.StatusDeclined},
		{"pending lookup", []int{502}, bank.LookupPending, nil, "POST LOOKUP", 503, ""},
		{"failed lookup", []int{503}, bank.LookupNotFound, errors.New("lookup unreachable"), "POST LOOKUP", 503, ""},
		{"other transport error", []int{-1}, bank.LookupNotFound, nil, "POST", 503, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				index := int(posts.Add(1) - 1)
				if !assert.Less(t, index, len(tc.posts)) {
					return
				}
				w.WriteHeader(tc.posts[index])
				_, _ = fmt.Fprint(w, `{"authorized":true}`)
			}))
			t.Cleanup(server.Close)
			client := imposter.NewClient(server.URL, time.Second)
			var events []string
			var sent bank.PaymentRequest
			attempt := 0
			store := repository.NewPaymentsRepository()
			provider := testPaymentBank{
				Provider: client,
				authorize: func(ctx context.Context, payment bank.PaymentRequest) (bool, *bank.AuthorizationFailure) {
					events = append(events, "POST")
					if attempt == 0 {
						sent = payment
					}
					assert.Equal(t, sent, payment)
					require.Less(t, attempt, len(tc.posts))
					status := tc.posts[attempt]
					attempt++
					switch status {
					case 0:
						return false, &bank.AuthorizationFailure{Error: models.GatewayError{Code: models.ProviderTimeout}, Action: bank.Retry}
					case -1:
						return false, &bank.AuthorizationFailure{Error: models.GatewayError{Code: models.ProviderBadGateway}}
					default:
						return client.Authorize(ctx, payment)
					}
				},
				lookup: func(_ context.Context, referenceID string) (bank.LookupStatus, error) {
					events = append(events, "LOOKUP")
					assert.Equal(t, sent.ReferenceID, referenceID)
					if attempt == len(tc.posts) {
						return tc.finalLookup, tc.lookupErr
					}
					return bank.LookupNotFound, nil
				},
			}
			handler := newRetryTestHandler(t, store, provider)
			var logs bytes.Buffer
			counters := new(recordedPaymentCounters)
			handler.counters, handler.logger = counters, slog.New(slog.NewJSONHandler(&logs, nil))
			handler.waitForRetry = func(_ context.Context, delay time.Duration) error {
				events = append(events, delay.String())
				return nil
			}
			response := httptest.NewRecorder()
			handler.PostHandler().ServeHTTP(response, newRetryTestRequest(context.Background()))
			require.Equal(t, tc.responseCode, response.Code, response.Body.String())
			assert.Equal(t, tc.events, strings.Join(events, " "))
			assert.Equal(t, []string{PostPaymentRoute}, counters.requests)
			require.Len(t, counters.outcomes, 1)
			if tc.responseCode == http.StatusCreated {
				assert.Equal(t, paymentOutcome{strings.ToLower(tc.paymentStatus), "none", "none"}, counters.outcomes[0])
				assert.Empty(t, logs.String())
			} else {
				assert.Equal(t, "bank", counters.outcomes[0].source)
				assert.Equal(t, "failed", counters.outcomes[0].outcome)
				assert.Equal(t, 1, strings.Count(logs.String(), "\n"))
				assert.NotEmpty(t, response.Header().Get("X-Request-ID"))
				switch tc.name {
				case "bank client timeout":
					assert.Equal(t, "timeout", counters.outcomes[0].reason)
				case "failed lookup":
					assert.Equal(t, "unavailable", counters.outcomes[0].reason)
				}
			}
			stored := store.GetSubmission(sent.ReferenceID)
			require.NotNil(t, stored)
			assert.Equal(t, imposter.ID, stored.ProviderID)
			assert.Equal(t, tc.paymentStatus, stored.Payment.PaymentStatus)
			assert.Equal(t, sent.ReferenceID, stored.Payment.Id)
			if tc.responseCode == http.StatusCreated {
				var payment models.PostPaymentResponse
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payment))
				assert.Equal(t, tc.paymentStatus, payment.PaymentStatus)
				assert.True(t, stored.Confirmed)
				assert.Equal(t, sent.ReferenceID, payment.Id)
				assert.Equal(t, &payment, store.GetPayment(payment.Id))
			} else {
				var fields map[string]string
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &fields))
				assert.Len(t, fields, 1)
				assert.NotEmpty(t, fields["message"])
				assert.False(t, stored.Confirmed)
				assert.Nil(t, store.GetPayment(sent.ReferenceID))
			}
		})
	}
}

func TestCancellationInterruptsPaymentRetryWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting := make(chan struct{})
	finished := make(chan struct{})
	var calls int
	var referenceID string
	provider := testPaymentBank{
		Provider: imposter.NewClient("", time.Second),
		authorize: func(_ context.Context, request bank.PaymentRequest) (bool, *bank.AuthorizationFailure) {
			calls++
			referenceID = request.ReferenceID
			return false, &bank.AuthorizationFailure{
				Error:      models.GatewayError{Code: models.ProviderRateLimited},
				Action:     bank.Retry,
				Diagnostic: models.BankError{HTTPStatus: http.StatusTooManyRequests, Body: "slow down"},
			}
		},
	}
	store := repository.NewPaymentsRepository()
	handler := newRetryTestHandler(t, store, provider)
	var logs bytes.Buffer
	counters := new(recordedPaymentCounters)
	handler.counters, handler.logger = counters, slog.New(slog.NewJSONHandler(&logs, nil))
	handler.waitForRetry = func(ctx context.Context, delay time.Duration) error {
		close(waiting)
		return waitForRetry(ctx, delay)
	}
	go func() {
		defer close(finished)
		handler.PostHandler().ServeHTTP(httptest.NewRecorder(), newRetryTestRequest(ctx))
	}()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("gateway did not begin the retry wait")
	}
	cancel()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("gateway did not cancel the retry wait")
	}
	assert.Equal(t, 1, calls)
	assert.Equal(t, []string{PostPaymentRoute}, counters.requests)
	assert.Equal(t, []paymentOutcome{{"cancelled", "none", "request_cancelled"}}, counters.outcomes)
	assert.Empty(t, logs.String())
	submission := store.GetSubmission(referenceID)
	require.NotNil(t, submission)
	assert.Equal(t, []models.BankError{{HTTPStatus: http.StatusTooManyRequests, Body: "slow down"}}, submission.BankErrors)

	retry := httptest.NewRecorder()
	handler.PostHandler().ServeHTTP(retry, newRetryTestRequest(context.Background()))
	require.Equal(t, http.StatusConflict, retry.Code)
	assert.JSONEq(t, fmt.Sprintf(`{"message":"Duplicate payment request","id":%q}`, referenceID), retry.Body.String())
	assert.Equal(t, 1, calls)
}

func newRetryTestHandler(t *testing.T, store paymentStore, provider bank.Provider) *PaymentsHandler {
	t.Helper()
	var registry bank.Registry
	require.NoError(t, registry.Register(imposter.ID, provider))
	return NewPaymentsHandler(store, repository.NewRequestsRepository(), registry, func(string) string { return imposter.ID }, nil, nil)
}

func newRetryTestRequest(ctx context.Context) *http.Request {
	year := time.Now().UTC().Year() + 1
	body := fmt.Sprintf(`{"merchant_id":"merchant","request_key":"test-retry","card_number":"2222405343240020","expiry_month":12,"expiry_year":%d,"currency":"GBP","amount":100,"cvv":"012"}`, year)
	return httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(body)).WithContext(ctx)
}
