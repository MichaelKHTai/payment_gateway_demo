package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testPaymentBank struct {
	authorize func(context.Context, bank.PaymentRequest) (bool, error)
	lookup    func(context.Context, string) (bank.LookupStatus, error)
}

func (b testPaymentBank) Authorize(ctx context.Context, payment bank.PaymentRequest) (bool, error) {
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
		{"bank request timeout", []int{408, 408, 408, 408}, bank.LookupNotFound, nil, "POST 2s POST 4s POST 8s POST", 408, models.StatusDeclined},
		{"rate limited", []int{429, 429, 429, 429}, bank.LookupNotFound, nil, "POST 2s POST 4s POST 8s POST", 429, models.StatusDeclined},
		{"bank client timeout", []int{0, 0, 0, 0}, bank.LookupNotFound, nil, "POST 2s POST 4s POST 8s POST", 408, models.StatusDeclined},
		{"mixed retry paths", []int{429, 503, 429, 200}, bank.LookupNotFound, nil, "POST 2s POST LOOKUP POST 8s POST", 201, models.StatusAuthorized},
		{"mixed terminal bank status", []int{429, 503, 408, 504}, bank.LookupNotFound, nil, "POST 2s POST LOOKUP POST 8s POST LOOKUP", 504, models.StatusDeclined},
		{"lookup after last POST", []int{502, 503, 504, 503}, bank.LookupNotFound, nil, "POST LOOKUP POST LOOKUP POST LOOKUP POST LOOKUP", 503, models.StatusDeclined},
		{"confirmed on final lookup", []int{502, 503, 504, 503}, bank.LookupAuthorized, nil, "POST LOOKUP POST LOOKUP POST LOOKUP POST LOOKUP", 201, models.StatusAuthorized},
		{"confirmed bank decline", []int{504}, bank.LookupDeclined, nil, "POST LOOKUP", 201, models.StatusDeclined},
		{"pending lookup", []int{502}, bank.LookupPending, nil, "POST LOOKUP", 502, models.StatusDeclined},
		{"failed lookup", []int{503}, bank.LookupNotFound, errors.New("lookup unreachable"), "POST LOOKUP", 503, models.StatusDeclined},
		{"other transport error", []int{-1}, bank.LookupNotFound, nil, "POST", 502, models.StatusDeclined},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []string
			var sent bank.PaymentRequest
			attempt := 0
			store := repository.NewPaymentsRepository()
			provider := testPaymentBank{
				authorize: func(_ context.Context, payment bank.PaymentRequest) (bool, error) {
					events = append(events, "POST")
					if attempt == 0 {
						sent = payment
					}
					assert.Equal(t, sent, payment)
					require.Less(t, attempt, len(tc.posts))
					status := tc.posts[attempt]
					attempt++
					switch status {
					case http.StatusOK:
						return true, nil
					case 0:
						return false, context.DeadlineExceeded
					case -1:
						return false, errors.New("connection failed")
					default:
						return false, &bank.ResponseError{StatusCode: status}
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
			handler := NewPaymentsHandler(store, provider)
			handler.waitForRetry = func(_ context.Context, delay time.Duration) error {
				events = append(events, delay.String())
				return nil
			}
			response := httptest.NewRecorder()
			handler.PostHandler().ServeHTTP(response, newRetryTestRequest(context.Background()))
			require.Equal(t, tc.responseCode, response.Code, response.Body.String())
			assert.Equal(t, tc.events, strings.Join(events, " "))
			var payment models.PostPaymentResponse
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payment))
			assert.Equal(t, tc.paymentStatus, payment.PaymentStatus)
			stored := store.GetSubmission(sent.ReferenceID)
			require.NotNil(t, stored)
			assert.Equal(t, tc.paymentStatus, stored.Payment.PaymentStatus)
			assert.Equal(t, sent.ReferenceID, stored.Payment.Id)
			if tc.responseCode == http.StatusCreated {
				assert.True(t, stored.Confirmed)
				assert.Equal(t, sent.ReferenceID, payment.Id)
				assert.Equal(t, &payment, store.GetPayment(payment.Id))
			} else {
				assert.Empty(t, payment.Id)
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
		authorize: func(_ context.Context, request bank.PaymentRequest) (bool, error) {
			calls++
			referenceID = request.ReferenceID
			return false, &bank.ResponseError{StatusCode: http.StatusTooManyRequests, Body: "slow down"}
		},
	}
	store := repository.NewPaymentsRepository()
	handler := NewPaymentsHandler(store, provider)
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
	submission := store.GetSubmission(referenceID)
	require.NotNil(t, submission)
	assert.Equal(t, []models.BankError{{HTTPStatus: http.StatusTooManyRequests, Body: "slow down"}}, submission.BankErrors)
}

func newRetryTestRequest(ctx context.Context) *http.Request {
	year := time.Now().UTC().Year() + 1
	body := fmt.Sprintf(`{"card_number":"2222405343240020","expiry_month":12,"expiry_year":%d,"currency":"GBP","amount":100,"cvv":"012"}`, year)
	return httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(body)).WithContext(ctx)
}
