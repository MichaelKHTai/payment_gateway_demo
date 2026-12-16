package api

import (
	"fmt"
	"net/http"

	"github.com/VictoriaMetrics/metrics"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/handlers"
)

type paymentCounters struct {
	set      *metrics.Set
	requests map[string]*metrics.Counter
}

func newPaymentCounters() *paymentCounters {
	set := metrics.NewSet()
	requests := make(map[string]*metrics.Counter, 2)
	for _, route := range []string{handlers.PostPaymentRoute, handlers.GetPaymentRoute} {
		requests[route] = set.NewCounter(fmt.Sprintf(`payment_gateway_requests_total{route=%q}`, route))
	}
	return &paymentCounters{set: set, requests: requests}
}

func (c *paymentCounters) RecordRequest(route string) {
	c.requests[route].Inc()
}

func (c *paymentCounters) RecordOutcome(route, outcome, source, reason string) {
	name := fmt.Sprintf(`payment_gateway_request_outcomes_total{route=%q,outcome=%q,source=%q,reason=%q}`, route, outcome, source, reason)
	c.set.GetOrCreateCounter(name).Inc()
}

func (c *paymentCounters) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	c.set.WritePrometheus(w)
}
