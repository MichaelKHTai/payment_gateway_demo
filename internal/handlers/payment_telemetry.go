package handlers

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
)

const (
	PostPaymentRoute = "POST /api/payments"
	GetPaymentRoute  = "GET /api/payments/{id}"
)

type PaymentCounters interface {
	RecordRequest(route string)
	RecordOutcome(route, outcome, source, reason string)
}

type paymentOutcome struct {
	outcome string
	source  string
	reason  string
}

func (h *PaymentsHandler) observe(route string, handle func(http.ResponseWriter, *http.Request) paymentOutcome) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.counters != nil {
			h.counters.RecordRequest(route)
		}
		var result paymentOutcome
		if err := r.Context().Err(); err != nil {
			result = cancelledPayment(err)
		} else {
			result = handle(w, r)
		}
		if h.counters != nil {
			h.counters.RecordOutcome(route, result.outcome, result.source, result.reason)
		}
	}
}

func cancelledPayment(err error) paymentOutcome {
	reason := "request_cancelled"
	if err == context.DeadlineExceeded {
		reason = "request_deadline_exceeded"
	}
	return paymentOutcome{"cancelled", "none", reason}
}

func (h *PaymentsHandler) writePreparationFailure(w http.ResponseWriter, reason string) paymentOutcome {
	result := paymentOutcome{"failed", "gateway", reason}
	return h.writePaymentError(w, result, models.GatewayError{Code: models.PaymentPreparationFailed})
}

func (h *PaymentsHandler) writeAuthorizationFailure(w http.ResponseWriter, failure *bank.AuthorizationFailure, paymentID, providerID string) paymentOutcome {
	attrs := []any{slog.String("payment_id", paymentID)}
	if failure.Error.Code == models.PaymentPreparationFailed {
		return h.writePaymentError(w, paymentOutcome{"failed", "gateway", "bank_request_preparation_failed"}, failure.Error, attrs...)
	}
	reason := bankFailureReason(failure)
	if reason == "" {
		return h.writePaymentError(w, paymentOutcome{"failed", "gateway", "unexpected_error"}, failure.Error, attrs...)
	}
	attrs = append(attrs, slog.String("provider", providerID))
	if status := failure.Diagnostic.HTTPStatus; status != 0 {
		attrs = append(attrs, slog.Int("upstream_status", status))
	}
	return h.writePaymentError(w, paymentOutcome{"failed", "bank", reason}, failure.Error, attrs...)
}

func (h *PaymentsHandler) writePaymentError(w http.ResponseWriter, result paymentOutcome, failure models.GatewayError, details ...any) paymentOutcome {
	status, response := failure.Response()
	requestID := rand.Text()
	w.Header().Set("X-Request-ID", requestID)
	if h.logger != nil {
		attrs := []any{
			slog.String("route", PostPaymentRoute),
			slog.String("source", result.source),
			slog.String("reason", result.reason),
			slog.String("request_id", requestID),
		}
		h.logger.Error(response.Message, append(attrs, details...)...)
	}
	writeJSON(w, status, response)
	return result
}

func bankFailureReason(failure *bank.AuthorizationFailure) string {
	switch failure.Error.Code {
	case models.ProviderTimeout:
		return "timeout"
	case models.ProviderRateLimited:
		return "rate_limited"
	case models.ProviderAuthenticationFailed:
		return "authentication_failed"
	case models.ProviderUnavailable:
		return "unavailable"
	case models.ProviderBadGateway:
		switch failure.BadGatewayReason {
		case bank.TransportError:
			return "transport_error"
		case bank.InvalidResponse:
			return "invalid_response"
		case bank.UnexpectedStatus:
			return "unexpected_status"
		}
		return "bad_gateway"
	}
	return ""
}
