package models_test

import (
	"net/http"
	"testing"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/stretchr/testify/assert"
)

func TestGatewayErrorResponse(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    models.GatewayErrorCode
		status  int
		message string
	}{
		{"bad gateway", models.ProviderBadGateway, http.StatusServiceUnavailable, "Could not obtain a bank decision"},
		{"timeout", models.ProviderTimeout, http.StatusServiceUnavailable, "The bank did not respond in time"},
		{"rate limited", models.ProviderRateLimited, http.StatusServiceUnavailable, "The bank rate limit was reached"},
		{"unavailable", models.ProviderUnavailable, http.StatusServiceUnavailable, "The bank is temporarily unavailable"},
		{"authentication failed", models.ProviderAuthenticationFailed, http.StatusServiceUnavailable, "The gateway could not authenticate with the bank"},
		{"payment preparation failed", models.PaymentPreparationFailed, http.StatusInternalServerError, "Could not prepare the payment request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, response := (models.GatewayError{Code: tc.code}).Response()
			assert.Equal(t, tc.status, status)
			assert.Equal(t, tc.message, response.Message)
		})
	}
}
