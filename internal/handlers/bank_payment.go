package handlers

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
)

var retryDelays = [...]time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}

func (h *PaymentsHandler) submitPayment(ctx context.Context, payment bank.PaymentRequest, submission *models.PaymentSubmission) (paymentStatus string, httpStatus int) {
	for attempt := 0; ctx.Err() == nil; attempt++ {
		authorized, err := h.bank.Authorize(ctx, payment)
		if err == nil {
			return bankDecision(authorized), http.StatusCreated
		}
		if errors.Is(err, bank.ErrRequestSetup) {
			return models.StatusRejected, http.StatusInternalServerError
		}

		bankStatus := 0
		var responseError *bank.ResponseError
		var networkError net.Error
		switch {
		case errors.As(err, &responseError):
			bankStatus = responseError.StatusCode
			submission.BankErrors = append(submission.BankErrors, models.BankError{HTTPStatus: bankStatus, Body: responseError.Body})
		case errors.As(err, &networkError) && networkError.Timeout():
			bankStatus = http.StatusRequestTimeout
		}
		if ctx.Err() != nil {
			break
		}

		switch bankStatus {
		case http.StatusRequestTimeout, http.StatusTooManyRequests:
			if attempt == len(retryDelays) {
				return models.StatusDeclined, bankStatus
			}
			if h.waitForRetry(ctx, retryDelays[attempt]) != nil {
				return models.StatusDeclined, bankStatus
			}
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			lookup, err := h.bank.LookupPayment(ctx, payment.ReferenceID)
			if err != nil {
				return models.StatusDeclined, bankStatus
			}
			switch lookup {
			case bank.LookupAuthorized, bank.LookupDeclined:
				return bankDecision(lookup == bank.LookupAuthorized), http.StatusCreated
			case bank.LookupNotFound:
				if attempt == len(retryDelays) {
					return models.StatusDeclined, bankStatus
				}
			default:
				return models.StatusDeclined, bankStatus
			}
		default:
			if bankStatus >= 400 && bankStatus < 600 {
				return models.StatusDeclined, bankStatus
			}
			return models.StatusDeclined, http.StatusBadGateway
		}
	}
	return models.StatusDeclined, http.StatusBadGateway
}

func bankDecision(authorized bool) string {
	if authorized {
		return models.StatusAuthorized
	}
	return models.StatusDeclined
}

func waitForRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
