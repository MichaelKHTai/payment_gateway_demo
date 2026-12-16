package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestProviderRouting(t *testing.T) {
	const yenID = "yen_bank"
	const token = "dummy-auth-token"
	var imposterCalls, yenCalls atomic.Int32
	var yenReference atomic.Value
	bankServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/payments":
			imposterCalls.Add(1)
			assert.Empty(t, r.Header.Get("Authorization"))
			_, _ = fmt.Fprint(w, `{"authorized":true}`)
		case "/authorizations":
			yenCalls.Add(1)
			assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
			var payment yenPaymentRequest
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&payment)) {
				return
			}
			yenReference.Store(payment.Reference)
			assert.Regexp(t, uuidV4Pattern, payment.Reference)
			assert.Equal(t, "JPY", payment.Currency)
			if payment.Value > 100 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = fmt.Fprint(w, token)
				return
			}
			assert.Equal(t, 100, payment.Value)
			_, _ = fmt.Fprint(w, `{"decision":"approved"}`)
		default:
			t.Errorf("unexpected request path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(bankServer.Close)

	config, err := json.Marshal(map[string]providerConfig{
		imposter.ID: {Endpoint: bankServer.URL + "/payments"},
		yenID:       {Endpoint: bankServer.URL + "/authorizations", Credentials: map[string]string{"token": token}},
	})
	require.NoError(t, err)
	providers, err := loadProviders(writeProviderConfig(t, string(config)), map[string]providerFactory{
		imposter.ID: func(config providerConfig) (bank.Provider, error) {
			return imposter.NewClient(config.Endpoint, time.Second), nil
		},
		yenID: func(config providerConfig) (bank.Provider, error) {
			if config.Credentials["token"] == "" {
				return nil, errors.New("token credential is required")
			}
			return &yenTestProvider{config: config, client: &http.Client{Timeout: time.Second}}, nil
		},
	})
	require.NoError(t, err)
	store := &trackedPayments{PaymentsRepository: repository.NewPaymentsRepository()}
	selector := func(cardNumber string) string {
		switch cardNumber[len(cardNumber)-1] {
		case '1':
			return yenID
		case '2':
			return "unknown_provider"
		default:
			return selectProvider(cardNumber)
		}
	}
	counters := newPaymentCounters()
	gateway := newAPI(handlers.NewPaymentsHandler(store, repository.NewRequestsRepository(), providers, selector, counters, nil), counters, nil)
	post := func(cardSuffix, currency string, amount int) *httptest.ResponseRecorder {
		expiryYear := time.Now().UTC().Year() + 1
		requestKey := fmt.Sprintf("payment-%s-%d", cardSuffix, amount)
		body := fmt.Sprintf(`{"merchant_id":"merchant","request_key":%q,"card_number":"222240534324002%s","expiry_month":10,"expiry_year":%d,"currency":%q,"amount":%d,"cvv":"012"}`, requestKey, cardSuffix, expiryYear, currency, amount)
		response := httptest.NewRecorder()
		gateway.router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(body)))
		return response
	}

	response := post("2", "GBP", 100)
	require.Equal(t, http.StatusInternalServerError, response.Code)
	assert.JSONEq(t, `{"message":"Could not prepare the payment request"}`, response.Body.String())
	response = post("3", "JPY", 100)
	require.Equal(t, http.StatusBadRequest, response.Code)
	assert.JSONEq(t, `{"payment_status":"Rejected","message":"currency must be GBP, USD, or EUR"}`, response.Body.String())
	assert.Zero(t, store.started.Load())
	assert.Zero(t, yenCalls.Load())
	assert.Zero(t, imposterCalls.Load())

	response = post("1", "jpy", 100)
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	var payment models.PostPaymentResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &payment))
	assert.Equal(t, "JPY", payment.Currency)
	assert.Equal(t, models.StatusAuthorized, payment.PaymentStatus)
	assert.Equal(t, yenReference.Load(), payment.Id)
	assert.NotContains(t, response.Body.String(), yenID)
	assert.Equal(t, yenID, store.GetSubmission(payment.Id).ProviderID)
	get := httptest.NewRecorder()
	gateway.router.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/api/payments/"+payment.Id, nil))
	require.Equal(t, http.StatusOK, get.Code)
	assert.JSONEq(t, response.Body.String(), get.Body.String())

	response = post("1", "jpy", 101)
	require.Equal(t, http.StatusServiceUnavailable, response.Code)
	assert.JSONEq(t, `{"message":"Could not obtain a bank decision"}`, response.Body.String())
	assert.EqualValues(t, 2, yenCalls.Load())
	assert.Zero(t, imposterCalls.Load())
	failed := store.GetSubmission(yenReference.Load().(string))
	require.NotNil(t, failed)
	assert.Equal(t, yenID, failed.ProviderID)
	assert.False(t, failed.Confirmed)
	assert.Equal(t, []models.BankError{{HTTPStatus: http.StatusServiceUnavailable}}, failed.BankErrors)

	response = post("3", "GBP", 100)
	require.Equal(t, http.StatusCreated, response.Code)
	assert.EqualValues(t, 1, imposterCalls.Load())
}

func TestProviderConfigStartup(t *testing.T) {
	const valid = `{"imposter_bank":{"endpoint":"http://localhost:8080/payments"}}`
	gateway, err := New(writeProviderConfig(t, valid), nil)
	require.NoError(t, err)
	require.NotNil(t, gateway)
	_, err = New(filepath.Join(t.TempDir(), "missing.json"), nil)
	require.ErrorContains(t, err, "open provider configuration")

	for _, tc := range []struct{ name, config, message string }{
		{"missing provider", `{}`, "missing configuration"},
		{"invalid endpoint", `{"imposter_bank":{"endpoint":"http://dummy-secret@%"}}`, "invalid endpoint"},
		{"invalid credentials", `{"imposter_bank":{"endpoint":"http://localhost/payments","credentials":"dummy-secret"}}`, "endpoint or credentials"},
		{"unknown provider", `{"dummy-secret":{"endpoint":"http://localhost/payments"}}`, "unknown provider ID"},
		{"duplicate provider", `{"imposter_bank":{"endpoint":"http://localhost/payments"},"imposter_bank":{"endpoint":"http://localhost/payments"}}`, "duplicate configuration"},
		{"trailing JSON", valid + ` {}`, "one JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(writeProviderConfig(t, tc.config), nil)
			require.ErrorContains(t, err, tc.message)
			assert.NotContains(t, err.Error(), "dummy-secret")
		})
	}
}

func writeProviderConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "providers.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	return path
}

type yenPaymentRequest struct {
	Reference string `json:"merchant_ref"`
	Currency  string `json:"iso_currency"`
	Value     int    `json:"value"`
}

type yenTestProvider struct {
	config providerConfig
	client *http.Client
}

func (*yenTestProvider) Currencies() []string { return []string{"JPY"} }
func (*yenTestProvider) MaxAttempts() int     { return 2 }
func (*yenTestProvider) RetryDelay(int, bank.AuthorizationFailure) time.Duration {
	return 0
}

func (p *yenTestProvider) Authorize(ctx context.Context, payment bank.PaymentRequest) (bool, *bank.AuthorizationFailure) {
	failure := &bank.AuthorizationFailure{Error: models.GatewayError{Code: models.ProviderBadGateway}, Action: bank.Stop}
	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(yenPaymentRequest{Reference: payment.ReferenceID, Currency: payment.Currency, Value: payment.Amount}); err != nil {
		return false, failure
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.config.Endpoint, &body)
	if err != nil {
		return false, failure
	}
	request.Header.Set("Authorization", "Bearer "+p.config.Credentials["token"])
	response, err := p.client.Do(request)
	if err != nil {
		return false, failure
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		failure.Diagnostic.HTTPStatus = response.StatusCode
		return false, failure
	}
	var result struct {
		Decision string `json:"decision"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return false, failure
	}
	return result.Decision == "approved", nil
}

func (*yenTestProvider) LookupPayment(context.Context, string) (bank.LookupStatus, error) {
	panic("unexpected lookup for the JPY test provider")
}
