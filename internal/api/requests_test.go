package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestDuplicatePaymentRequest(t *testing.T) {
	var calls atomic.Int32
	bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"authorized":true}`)
	}))
	t.Cleanup(bankServer.Close)
	config := fmt.Sprintf(`{"imposter_bank":{"endpoint":%q}}`, bankServer.URL)
	gateway, err := New(writeProviderConfig(t, config), nil)
	require.NoError(t, err)

	serve := func(request *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		gateway.router.ServeHTTP(response, request)
		return response
	}
	post := func(merchantID, requestKey string) string {
		response := serve(bankTestRequest(merchantID, requestKey))
		require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
		var payment models.PostPaymentResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payment))
		require.Regexp(t, uuidV4Pattern, payment.Id)
		return payment.Id
	}

	originalID := post("merchant", "order-1")
	for _, retry := range []*http.Request{
		bankTestRequest("merchant", "order-1"),
		httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(`{"merchant_id":"merchant","request_key":"order-1","expiry_year":2000}`)),
	} {
		response := serve(retry)
		require.Equal(t, http.StatusConflict, response.Code)
		assert.JSONEq(t, fmt.Sprintf(`{"message":"Duplicate payment request","id":%q}`, originalID), response.Body.String())
	}
	assert.EqualValues(t, 1, calls.Load())
	assert.Equal(t, http.StatusOK, serve(httptest.NewRequest(http.MethodGet, "/api/payments/"+originalID, nil)).Code)

	otherMerchantID := post("Merchant", "order-1")
	otherKeyID := post("merchant", "Order-1")
	assert.NotEqual(t, originalID, otherMerchantID)
	assert.NotEqual(t, originalID, otherKeyID)
	assert.NotEqual(t, otherMerchantID, otherKeyID)
	assert.EqualValues(t, 3, calls.Load())
}

func TestConcurrentPaymentRequestsClaimKeyOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var calls atomic.Int32
	bankStarted := make(chan string, 2)
	releaseBank := make(chan struct{})
	bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request imposterPaymentRequest
		if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&request)) {
			return
		}
		calls.Add(1)
		bankStarted <- request.ReferenceID
		select {
		case <-releaseBank:
			fmt.Fprint(w, `{"authorized":true}`)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(bankServer.Close)

	// Both requests pass the initial lookup before either can claim the key.
	validating := make(chan struct{}, 2)
	releaseValidation := make(chan struct{})
	selector := func(cardNumber string) string {
		validating <- struct{}{}
		select {
		case <-releaseValidation:
		case <-ctx.Done():
		}
		return selectProvider(cardNumber)
	}
	var providers bank.Registry
	require.NoError(t, providers.Register(imposter.ID, imposter.NewClient(bankServer.URL, 5*time.Second)))
	counters := newPaymentCounters()
	handler := handlers.NewPaymentsHandler(repository.NewPaymentsRepository(), repository.NewRequestsRepository(), providers, selector, counters, nil)
	gateway := newAPI(handler, counters, nil)

	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			response := httptest.NewRecorder()
			gateway.router.ServeHTTP(response, bankTestRequest("merchant", "order-1").WithContext(ctx))
			responses <- response
		}()
	}
	for range 2 {
		select {
		case <-validating:
		case <-ctx.Done():
			t.Fatal("both requests did not reach provider selection")
		}
	}
	close(releaseValidation)

	var paymentID string
	select {
	case paymentID = <-bankStarted:
	case <-ctx.Done():
		t.Fatal("neither request reached the bank")
	}
	select {
	case conflict := <-responses:
		require.Equal(t, http.StatusConflict, conflict.Code, conflict.Body.String())
		assert.JSONEq(t, fmt.Sprintf(`{"message":"Duplicate payment request","id":%q}`, paymentID), conflict.Body.String())
	case <-ctx.Done():
		t.Fatal("duplicate did not return while the bank call was pending")
	}
	paymentURL := "/api/payments/" + paymentID
	pending := httptest.NewRecorder()
	gateway.router.ServeHTTP(pending, httptest.NewRequest(http.MethodGet, paymentURL, nil))
	assert.Equal(t, http.StatusNotFound, pending.Code)

	close(releaseBank)
	select {
	case created := <-responses:
		require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
		confirmed := httptest.NewRecorder()
		gateway.router.ServeHTTP(confirmed, httptest.NewRequest(http.MethodGet, paymentURL, nil))
		require.Equal(t, http.StatusOK, confirmed.Code)
		assert.JSONEq(t, created.Body.String(), confirmed.Body.String())
	case <-ctx.Done():
		t.Fatal("original request did not return after the bank decision")
	}
	assert.EqualValues(t, 1, calls.Load())
}
