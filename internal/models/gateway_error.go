package models

import "net/http"

type GatewayErrorCode uint8

const (
	ProviderBadGateway GatewayErrorCode = iota
	ProviderTimeout
	ProviderRateLimited
	ProviderUnavailable
	ProviderAuthenticationFailed
	PaymentPreparationFailed
)

type GatewayError struct {
	Code GatewayErrorCode
}

func (e GatewayError) Response() (int, ErrorResponse) {
	if e.Code == PaymentPreparationFailed {
		return http.StatusInternalServerError, ErrorResponse{Message: "Could not prepare the payment request"}
	}

	var message string
	switch e.Code {
	case ProviderTimeout:
		message = "The bank did not respond in time"
	case ProviderRateLimited:
		message = "The bank rate limit was reached"
	case ProviderUnavailable:
		message = "The bank is temporarily unavailable"
	case ProviderAuthenticationFailed:
		message = "The gateway could not authenticate with the bank"
	default:
		message = "Could not obtain a bank decision"
	}
	return http.StatusServiceUnavailable, ErrorResponse{Message: message}
}
