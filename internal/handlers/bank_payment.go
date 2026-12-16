package handlers

import (
	"context"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
)

func (h *PaymentsHandler) submitPayment(ctx context.Context, provider bank.Provider, payment bank.PaymentRequest, submission *models.PaymentSubmission) (bool, *bank.AuthorizationFailure) {
	maxAttempts := provider.MaxAttempts()
	for attempt := 0; attempt < maxAttempts && ctx.Err() == nil; attempt++ {
		authorized, failure := provider.Authorize(ctx, payment)
		if failure == nil {
			return authorized, nil
		}
		if failure.Diagnostic.HTTPStatus != 0 || failure.Diagnostic.Body != "" {
			submission.BankErrors = append(submission.BankErrors, failure.Diagnostic)
		}
		if ctx.Err() != nil {
			return false, failure
		}

		retryNumber := attempt + 1
		hasAttemptsLeft := retryNumber < maxAttempts
		switch failure.Action {
		case bank.Retry:
			if hasAttemptsLeft && h.waitForRetry(ctx, provider.RetryDelay(retryNumber, *failure)) == nil {
				continue
			}
		case bank.Lookup:
			lookup, err := provider.LookupPayment(ctx, payment.ReferenceID)
			if err != nil {
				return false, failure
			}
			switch lookup {
			case bank.LookupAuthorized, bank.LookupDeclined:
				return lookup == bank.LookupAuthorized, nil
			case bank.LookupNotFound:
				if hasAttemptsLeft {
					continue
				}
			}
		}
		return false, failure
	}
	return false, &bank.AuthorizationFailure{Error: models.GatewayError{Code: models.ProviderBadGateway}}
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
