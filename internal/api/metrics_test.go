package api

import (
	"bytes"
	"encoding/json"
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
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/handlers"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPaymentMetricsAndErrorLogs(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	type bankReply struct {
		status int
		body   string
	}
	var reply atomic.Pointer[bankReply]
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		response := reply.Load()
		if response == nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(response.status)
		_, _ = fmt.Fprint(w, response.body)
	}))
	defer upstream.Close()

	var providers bank.Registry
	require.NoError(t, providers.Register(imposter.ID, imposter.NewClient(upstream.URL, time.Second)))
	counters := newPaymentCounters()
	gateway := newAPI(handlers.NewPaymentsHandler(repository.NewPaymentsRepository(), repository.NewRequestsRepository(), providers, selectProvider, counters, logger), counters, logger)
	serve := func(r *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		gateway.router.ServeHTTP(response, r)
		return response
	}
	get := func(path string) *httptest.ResponseRecorder {
		return serve(httptest.NewRequest(http.MethodGet, path, nil))
	}
	scrape := func() string {
		response := get("/metrics")
		require.Equal(t, http.StatusOK, response.Code)
		assert.Contains(t, response.Header().Get("Content-Type"), "text/plain")
		return response.Body.String()
	}

	initial := scrape()
	assert.Contains(t, initial, `payment_gateway_requests_total{route="POST /api/payments"} 0`)
	assert.Contains(t, initial, `payment_gateway_requests_total{route="GET /api/payments/{id}"} 0`)
	assert.NotContains(t, initial, "payment_gateway_request_outcomes_total")
	get("/ping?secret=hidden-query")
	get("/swagger/index.html")
	get("/api/payments/unknown-id")
	get("/api/payments/another-id")
	serve(httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader("{")))
	oversized := httptest.NewRequest(http.MethodPost, "/api/payments", strings.NewReader(strings.Repeat(" ", 64<<10+1)))
	oversized.ContentLength = -1
	serve(oversized)
	assert.Zero(t, calls.Load())
	assert.Empty(t, logs.String())

	reply.Store(&bankReply{200, `{"authorized":true}`})
	first := serve(bankTestRequest("metrics-merchant", "authorized-key"))
	require.Equal(t, http.StatusCreated, first.Code)
	var payment struct{ ID string }
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &payment))
	require.Equal(t, http.StatusOK, get("/api/payments/"+payment.ID).Code)
	require.Equal(t, http.StatusConflict, serve(bankTestRequest("metrics-merchant", "authorized-key")).Code)
	assert.EqualValues(t, 1, calls.Load())
	reply.Store(&bankReply{200, `{"authorized":false}`})
	require.Equal(t, http.StatusCreated, serve(bankTestRequest("metrics-merchant", "declined-key")).Code)
	assert.Empty(t, logs.String())

	ids := make(map[string]bool)
	for _, failure := range []struct {
		status int
		reason string
	}{
		{401, "authentication_failed"},
		{403, "authentication_failed"},
		{200, "invalid_response"},
	} {
		logs.Reset()
		reply.Store(&bankReply{failure.status, `{"detail":"private-bank-body"}`})
		requestKey := fmt.Sprintf("failure-%d-%s", failure.status, failure.reason)
		request := bankTestRequest("metrics-merchant", requestKey)
		request.URL.RawQuery = "secret=hidden-query"
		request.Header.Set("Authorization", "dummy-credential")
		response := serve(request)
		require.Equal(t, http.StatusServiceUnavailable, response.Code)
		id := response.Header().Get("X-Request-ID")
		require.NotEmpty(t, id)
		assert.False(t, ids[id])
		ids[id] = true

		raw := logs.String()
		require.Equal(t, 1, strings.Count(raw, "\n"))
		var event map[string]any
		require.NoError(t, json.Unmarshal([]byte(raw), &event))
		assert.Equal(t, "ERROR", event["level"])
		assert.Equal(t, id, event["request_id"])
		assert.Equal(t, handlers.PostPaymentRoute, event["route"])
		assert.Equal(t, "bank", event["source"])
		assert.Equal(t, failure.reason, event["reason"])
		assert.Equal(t, imposter.ID, event["provider"])
		assert.Equal(t, float64(failure.status), event["upstream_status"])
		assert.Regexp(t, uuidV4Pattern, event["payment_id"])

		for _, secret := range []string{"2222405343240020", "hidden-query", "dummy-credential", "private-bank-body", "metrics-merchant", requestKey, `"cvv"`, `"expiry_month"`, `"card_number_last_four"`} {
			assert.NotContains(t, raw, secret)
			assert.NotContains(t, scrape(), secret)
		}
		assert.NotContains(t, scrape(), id)
	}

	final := scrape()
	for _, sample := range []string{
		`payment_gateway_requests_total{route="POST /api/payments"} 8`,
		`payment_gateway_requests_total{route="GET /api/payments/{id}"} 3`,
		`payment_gateway_request_outcomes_total{route="GET /api/payments/{id}",outcome="failed",source="merchant",reason="payment_not_found"} 2`,
		`payment_gateway_request_outcomes_total{route="GET /api/payments/{id}",outcome="retrieved",source="none",reason="none"} 1`,
		`payment_gateway_request_outcomes_total{route="POST /api/payments",outcome="failed",source="merchant",reason="invalid_json"} 1`,
		`payment_gateway_request_outcomes_total{route="POST /api/payments",outcome="failed",source="merchant",reason="request_too_large"} 1`,
		`payment_gateway_request_outcomes_total{route="POST /api/payments",outcome="failed",source="merchant",reason="duplicate_request"} 1`,
		`payment_gateway_request_outcomes_total{route="POST /api/payments",outcome="authorized",source="none",reason="none"} 1`,
		`payment_gateway_request_outcomes_total{route="POST /api/payments",outcome="declined",source="none",reason="none"} 1`,
		`payment_gateway_request_outcomes_total{route="POST /api/payments",outcome="failed",source="bank",reason="authentication_failed"} 2`,
		`payment_gateway_request_outcomes_total{route="POST /api/payments",outcome="failed",source="bank",reason="invalid_response"} 1`,
	} {
		assert.Contains(t, final, sample)
	}
	assert.NotContains(t, final, "unknown-id")
	assert.NotContains(t, final, "another-id")
}

func TestGatewayFailureTelemetry(t *testing.T) {
	for _, tc := range []struct {
		reason     string
		configured bool
	}{
		{"provider_not_registered", false},
		{"bank_request_preparation_failed", true},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			var providers bank.Registry
			if tc.configured {
				require.NoError(t, providers.Register(imposter.ID, imposter.NewClient("http://[", time.Second)))
			}
			counters := newPaymentCounters()
			gateway := newAPI(handlers.NewPaymentsHandler(repository.NewPaymentsRepository(), repository.NewRequestsRepository(), providers, selectProvider, counters, logger), counters, logger)
			response := httptest.NewRecorder()
			gateway.router.ServeHTTP(response, bankTestRequest("metrics-merchant", "setup-failure"))
			require.Equal(t, http.StatusInternalServerError, response.Code)
			requestID := response.Header().Get("X-Request-ID")
			require.NotEmpty(t, requestID)
			var event map[string]any
			require.Equal(t, 1, strings.Count(logs.String(), "\n"))
			require.NoError(t, json.Unmarshal(logs.Bytes(), &event))
			assert.Equal(t, requestID, event["request_id"])
			assert.Equal(t, "ERROR", event["level"])
			assert.Equal(t, "gateway", event["source"])
			assert.Equal(t, tc.reason, event["reason"])
			if tc.configured {
				assert.Regexp(t, uuidV4Pattern, event["payment_id"])
			}

			metrics := httptest.NewRecorder()
			gateway.router.ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			assert.Contains(t, metrics.Body.String(), fmt.Sprintf(`payment_gateway_request_outcomes_total{route="POST /api/payments",outcome="failed",source="gateway",reason=%q} 1`, tc.reason))
		})
	}
}
