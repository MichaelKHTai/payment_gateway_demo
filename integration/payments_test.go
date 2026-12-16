//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	paymentsPath    = "/api/payments"
	postRoute       = "POST /api/payments"
	getRoute        = "GET /api/payments/{id}"
	paymentNotFound = `{"message":"Payment not found"}`
)

var authorizedReply = bankReply{http.StatusOK, `{"authorized":true,"authorization_code":"bank-only-code"}`}

func paymentRequest() map[string]any {
	return map[string]any{
		"merchant_id": "merchant", "request_key": "order-1",
		"card_number": "2222405343240021", "cvv": "012",
		"currency": "gbp", "amount": 100,
		"expiry_month": 10, "expiry_year": time.Now().UTC().Year() + 1,
	}
}

func confirmedID(t *testing.T, result response) string {
	t.Helper()
	require.Equal(t, http.StatusCreated, result.status, "%s", result.body)
	var payment struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(result.body, &payment))
	id, err := uuid.Parse(payment.ID)
	require.NoError(t, err, "%q", payment.ID)
	require.Equal(t, uuid.Version(4), id.Version())
	require.Equal(t, id.String(), payment.ID)
	return payment.ID
}

func expectDuplicate(t *testing.T, result response, id string) {
	t.Helper()
	result.expectJSON(t, http.StatusConflict, fmt.Sprintf(`{"id":%q,"message":"Duplicate payment request"}`, id))
}

func expectConfirmedPayment(t *testing.T, g *gateway, post response, request map[string]any, decision, paymentType string) string {
	t.Helper()
	id := confirmedID(t, post)
	card := request["card_number"].(string)
	expected := encodeJSON(t, map[string]any{
		"id": id, "payment_status": decision, "type": paymentType,
		"card_number_last_four": card[len(card)-4:],
		"expiry_month":          request["expiry_month"],
		"expiry_year":           request["expiry_year"],
		"currency":              strings.ToUpper(request["currency"].(string)),
		"amount":                request["amount"],
	})
	post.expectJSON(t, http.StatusCreated, string(expected))
	g.request(t, http.MethodGet, paymentsPath+"/"+id, nil).expectJSON(t, http.StatusOK, string(expected))
	return id
}

func testPaymentRoundTrips(t *testing.T, binary string) {
	for _, tc := range []struct {
		name, card, currency, decision, paymentType string
		amount                                      int
		bankResponse                                bankReply
	}{
		{"authorized", "2222405343240021", "gbp", "Authorized", "payment", 100, authorizedReply},
		{"declined", "2222405343240022", "uSd", "Declined", "payment", 100, bankReply{http.StatusOK, `{"authorized":false}`}},
		{"verification", "2222405343240023", "EUR", "Authorized", "verification", 0, authorizedReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bank := scriptBank(t, tc.bankResponse)
			g := startGateway(t, binary, bank)
			before := readMetrics(t, g)
			request := paymentRequest()
			request["card_number"] = tc.card
			request["currency"] = tc.currency
			request["amount"] = tc.amount

			post := g.request(t, http.MethodPost, paymentsPath, encodeJSON(t, request))
			id := expectConfirmedPayment(t, g, post, request, tc.decision, tc.paymentType)
			assert.Equal(t, []bankRequest{{
				ReferenceID: id,
				CardNumber:  tc.card,
				ExpiryDate:  fmt.Sprintf("%02d/%04d", request["expiry_month"], request["expiry_year"]),
				Currency:    strings.ToUpper(tc.currency),
				Amount:      tc.amount,
				CVV:         "012",
			}}, bank.recordedRequests())
			expectMetricDeltas(t, g, before, map[string]int{
				requestMetric(postRoute): 1,
				requestMetric(getRoute):  1,
				outcomeMetric(postRoute, strings.ToLower(tc.decision), "none", "none"): 1,
				outcomeMetric(getRoute, "retrieved", "none", "none"):                   1,
			})
		})
	}
}

func testPaymentValidation(t *testing.T, binary string) {
	bank := scriptBank(t, authorizedReply)
	g := startGateway(t, binary, bank)
	for _, tc := range []struct {
		name, field, message string
		value                any
	}{
		{"missing merchant", "merchant_id", "merchant_id must be a nonblank string", nil},
		{"blank merchant", "merchant_id", "merchant_id must be a nonblank string", " "},
		{"missing request key", "request_key", "request_key must be a nonblank string", nil},
		{"blank request key", "request_key", "request_key must be a nonblank string", " "},
		{"invalid card", "card_number", "card_number must contain 14 to 19 digits", "123"},
		{"invalid CVV", "cvv", "cvv must contain 3 or 4 digits", "A12"},
		{"missing expiry year", "expiry_year", "expiry_year is required", nil},
		{"invalid expiry month", "expiry_month", "expiry_month must be between 1 and 12", 13},
		{"expired card", "expiry_year", "card has expired", time.Now().UTC().Year() - 1},
		{"invalid currency", "currency", "currency must contain 3 ASCII letters", "GB1"},
		{"unsupported currency", "currency", "currency must be GBP, USD, or EUR", "JPY"},
		{"missing amount", "amount", "amount must be a non-negative integer in minor units", nil},
		{"negative amount", "amount", "amount must be a non-negative integer in minor units", -1},
		{"fractional amount", "amount", "Expected one JSON payment request", 1.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := paymentRequest()
			if tc.value == nil {
				delete(request, tc.field)
			} else {
				request[tc.field] = tc.value
			}
			result := g.request(t, http.MethodPost, paymentsPath, encodeJSON(t, request))
			result.expectJSON(t, http.StatusBadRequest, fmt.Sprintf(`{"payment_status":"Rejected","message":%q}`, tc.message))
		})
	}

	valid := string(encodeJSON(t, paymentRequest()))
	for _, tc := range []struct {
		name, body string
	}{
		{"malformed JSON", `{"card_number":`},
		{"trailing JSON", valid + " {}"},
		{"oversized request", valid + strings.Repeat(" ", 64<<10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := g.request(t, http.MethodPost, paymentsPath, []byte(tc.body))
			result.expectJSON(t, http.StatusBadRequest, `{"payment_status":"Rejected","message":"Expected one JSON payment request"}`)
		})
	}
	require.Empty(t, bank.recordedRequests())
	id := confirmedID(t, g.request(t, http.MethodPost, paymentsPath, []byte(valid)))
	requests := bank.recordedRequests()
	require.Len(t, requests, 1)
	assert.Equal(t, id, requests[0].ReferenceID)
}

func testUnknownPayment(t *testing.T, binary string) {
	bank := scriptBank(t, authorizedReply)
	g := startGateway(t, binary, bank)
	g.request(t, http.MethodGet, paymentsPath+"/"+uuid.NewString(), nil).expectJSON(t, http.StatusNotFound, paymentNotFound)
	assert.Empty(t, bank.recordedRequests())
}

func testConfirmedDuplicate(t *testing.T, binary string) {
	bank := scriptBank(t, authorizedReply)
	g := startGateway(t, binary, bank)
	request := paymentRequest()
	body := encodeJSON(t, request)

	id := confirmedID(t, g.request(t, http.MethodPost, paymentsPath, body))
	expectDuplicate(t, g.request(t, http.MethodPost, paymentsPath, body), id)
	require.Len(t, bank.recordedRequests(), 1)

	request["merchant_id"] = "Merchant"
	otherID := confirmedID(t, g.request(t, http.MethodPost, paymentsPath, encodeJSON(t, request)))
	assert.NotEqual(t, id, otherID)
	requests := bank.recordedRequests()
	require.Len(t, requests, 2)
	assert.Equal(t, otherID, requests[1].ReferenceID)
}

func testPendingDuplicate(t *testing.T, binary string) {
	bankStarted := make(chan struct{})
	releaseBank := make(chan struct{})
	bank := startBank(t, func(w http.ResponseWriter, r *http.Request, attempt int) {
		if attempt == 1 {
			close(bankStarted)
			select {
			case <-releaseBank:
			case <-r.Context().Done():
				return
			case <-t.Context().Done():
				return
			}
		}
		authorizedReply.write(w)
	})
	g := startGateway(t, binary, bank)
	body := encodeJSON(t, paymentRequest())
	type requestResult struct {
		response response
		err      error
	}
	finished := make(chan requestResult, 1)
	go func() {
		result, err := g.send(t.Context(), http.MethodPost, paymentsPath, body)
		finished <- requestResult{result, err}
	}()

	select {
	case <-bankStarted:
	case result := <-finished:
		t.Fatalf("original POST finished before reaching the bank: status %d, body %s, error %v", result.response.status, result.response.body, result.err)
	case <-time.After(5 * time.Second):
		t.Fatal("original POST did not reach the bank")
	}
	id := bank.recordedRequests()[0].ReferenceID
	expectDuplicate(t, g.request(t, http.MethodPost, paymentsPath, body), id)
	g.request(t, http.MethodGet, paymentsPath+"/"+id, nil).expectJSON(t, http.StatusNotFound, paymentNotFound)
	close(releaseBank)

	select {
	case result := <-finished:
		require.NoError(t, result.err)
		require.Equal(t, id, confirmedID(t, result.response))
		g.request(t, http.MethodGet, paymentsPath+"/"+id, nil).expectJSON(t, http.StatusOK, string(result.response.body))
	case <-time.After(5 * time.Second):
		t.Fatal("original POST did not finish after the bank response")
	}
	assert.Len(t, bank.recordedRequests(), 1)
}

func testRateLimitRecovery(t *testing.T, binary string) {
	bank := scriptBank(t, bankReply{http.StatusTooManyRequests, `{"detail":"slow down"}`}, authorizedReply)
	g := startGateway(t, binary, bank)
	before := readMetrics(t, g)
	request := paymentRequest()
	result := g.request(t, http.MethodPost, paymentsPath, encodeJSON(t, request))
	id := expectConfirmedPayment(t, g, result, request, "Authorized", "payment")
	requests := bank.recordedRequests()
	require.Len(t, requests, 2)
	assert.Equal(t, id, requests[0].ReferenceID)
	assert.Equal(t, requests[0], requests[1])
	expectMetricDeltas(t, g, before, map[string]int{
		requestMetric(postRoute):                               1,
		requestMetric(getRoute):                                1,
		outcomeMetric(postRoute, "authorized", "none", "none"): 1,
		outcomeMetric(getRoute, "retrieved", "none", "none"):   1,
	})
}

func testUnavailableBank(t *testing.T, binary string) {
	bank := scriptBank(t, bankReply{http.StatusServiceUnavailable, `{"detail":"bank-only diagnostic"}`})
	g := startGateway(t, binary, bank)
	body := encodeJSON(t, paymentRequest())
	result := g.request(t, http.MethodPost, paymentsPath, body)
	result.expectJSON(t, http.StatusServiceUnavailable, `{"message":"The bank is temporarily unavailable"}`)

	requests := bank.recordedRequests()
	require.Len(t, requests, 4)
	id, err := uuid.Parse(requests[0].ReferenceID)
	require.NoError(t, err)
	for _, request := range requests[1:] {
		assert.Equal(t, requests[0], request)
	}
	expectDuplicate(t, g.request(t, http.MethodPost, paymentsPath, body), id.String())
	g.request(t, http.MethodGet, paymentsPath+"/"+id.String(), nil).expectJSON(t, http.StatusNotFound, paymentNotFound)
	assert.Len(t, bank.recordedRequests(), 4)
}

func testTerminalBankErrors(t *testing.T, binary string) {
	for _, tc := range []struct {
		name, reason, message string
		reply                 bankReply
	}{
		{"unauthorized", "authentication_failed", "The gateway could not authenticate with the bank",
			bankReply{http.StatusUnauthorized, `{"detail":"bank-only diagnostic"}`}},
		{"invalid decision", "invalid_response", "Could not obtain a bank decision",
			bankReply{http.StatusOK, `{"authorized":"bank-only diagnostic"}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bank := scriptBank(t, tc.reply)
			g := startGateway(t, binary, bank)
			before := readMetrics(t, g)
			result := g.request(t, http.MethodPost, paymentsPath, encodeJSON(t, paymentRequest()))
			result.expectJSON(t, http.StatusServiceUnavailable, fmt.Sprintf(`{"message":%q}`, tc.message))
			requestID := result.header.Get("X-Request-ID")
			require.NotEmpty(t, requestID)
			requests := bank.recordedRequests()
			require.Len(t, requests, 1)
			expectMetricDeltas(t, g, before, map[string]int{
				requestMetric(postRoute):                              1,
				outcomeMetric(postRoute, "failed", "bank", tc.reason): 1,
			})

			require.Eventually(t, func() bool {
				return strings.Contains(g.process.stdout.String(), "\n")
			}, time.Second, 10*time.Millisecond, "gateway did not emit a JSON error log")
			logs := g.process.stdout.String()
			var record map[string]any
			require.NoError(t, json.Unmarshal([]byte(logs), &record), "expected one JSON log record")
			delete(record, "time")
			assert.Equal(t, map[string]any{
				"level": "ERROR", "msg": tc.message, "route": postRoute,
				"source": "bank", "reason": tc.reason, "request_id": requestID,
				"payment_id": requests[0].ReferenceID, "provider": "imposter_bank",
				"upstream_status": float64(tc.reply.status),
			}, record)
		})
	}
}

func requestMetric(route string) string {
	return fmt.Sprintf(`payment_gateway_requests_total{route=%q}`, route)
}

func outcomeMetric(route, outcome, source, reason string) string {
	return fmt.Sprintf(`payment_gateway_request_outcomes_total{route=%q,outcome=%q,source=%q,reason=%q}`, route, outcome, source, reason)
}

func readMetrics(t *testing.T, g *gateway) map[string]int {
	t.Helper()
	result := g.request(t, http.MethodGet, "/metrics", nil)
	require.Equal(t, http.StatusOK, result.status, "%s", result.body)
	counters := make(map[string]int)
	for line := range strings.SplitSeq(string(result.body), "\n") {
		if !strings.HasPrefix(line, "payment_gateway_") {
			continue
		}
		separator := strings.LastIndexByte(line, ' ')
		require.Positive(t, separator, "%s", line)
		value, err := strconv.Atoi(line[separator+1:])
		require.NoError(t, err, "%s", line)
		counters[line[:separator]] = value
	}
	return counters
}

func expectMetricDeltas(t *testing.T, g *gateway, before, want map[string]int) {
	t.Helper()
	deltas := readMetrics(t, g)
	for name, value := range before {
		deltas[name] -= value
	}
	for name, delta := range deltas {
		if delta == 0 {
			delete(deltas, name)
		}
	}
	assert.Equal(t, want, deltas)
}
