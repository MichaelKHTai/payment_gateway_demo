package models_test

import (
	"net/http"
	"testing"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/stretchr/testify/assert"
)

func TestGatewayErrorResponse(t *testing.T) {
	declined := models.PaymentErrorResponse{
		PaymentStatus: models.StatusDeclined,
		Message:       "Could not obtain a bank decision",
	}
	rejected := models.PaymentErrorResponse{
		PaymentStatus: models.StatusRejected,
		Message:       "Could not process payment",
	}
	for _, tc := range []struct {
		name     string
		code     models.GatewayErrorCode
		status   int
		response models.PaymentErrorResponse
	}{
		{"bad gateway", models.ProviderBadGateway, http.StatusBadGateway, declined},
		{"request timeout", models.ProviderTimeout, http.StatusRequestTimeout, declined},
		{"rate limited", models.ProviderRateLimited, http.StatusTooManyRequests, declined},
		{"unavailable", models.ProviderUnavailable, http.StatusServiceUnavailable, declined},
		{"gateway timeout", models.ProviderGatewayTimeout, http.StatusGatewayTimeout, declined},
		{"payment preparation failed", models.PaymentPreparationFailed, http.StatusInternalServerError, rejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, response := (models.GatewayError{Code: tc.code}).Response()
			assert.Equal(t, tc.status, status)
			assert.Equal(t, tc.response, response)
		})
	}
}

func TestProviderHTTPErrorStatusBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name           string
		providerStatus int
		merchantStatus int
	}{
		{"below error range", 399, http.StatusBadGateway},
		{"first error status", http.StatusBadRequest, http.StatusBadRequest},
		{"server error", http.StatusInternalServerError, http.StatusInternalServerError},
		{"last error status", 599, 599},
		{"above error range", 600, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, response := models.ProviderHTTPError(tc.providerStatus).Response()
			assert.Equal(t, tc.merchantStatus, status)
			assert.Equal(t, models.PaymentErrorResponse{
				PaymentStatus: models.StatusDeclined,
				Message:       "Could not obtain a bank decision",
			}, response)
		})
	}
}
