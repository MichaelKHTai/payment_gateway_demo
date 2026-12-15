package models

import "net/http"

type GatewayErrorCode uint8

const (
	ProviderBadGateway GatewayErrorCode = iota
	ProviderTimeout
	ProviderRateLimited
	ProviderUnavailable
	ProviderGatewayTimeout
	PaymentPreparationFailed
	providerHTTPFailure
)

type GatewayError struct {
	Code           GatewayErrorCode
	providerStatus int
}

// ProviderHTTPError preserves the status for integrations whose existing
// merchant contract passes through provider HTTP errors.
func ProviderHTTPError(status int) GatewayError {
	if status < 400 || status >= 600 {
		return GatewayError{Code: ProviderBadGateway}
	}
	return GatewayError{Code: providerHTTPFailure, providerStatus: status}
}

func (e GatewayError) Response() (int, PaymentErrorResponse) {
	response := PaymentErrorResponse{
		PaymentStatus: StatusDeclined,
		Message:       "Could not obtain a bank decision",
	}
	switch e.Code {
	case PaymentPreparationFailed:
		return http.StatusInternalServerError, PaymentErrorResponse{
			PaymentStatus: StatusRejected,
			Message:       "Could not process payment",
		}
	case ProviderTimeout:
		return http.StatusRequestTimeout, response
	case ProviderRateLimited:
		return http.StatusTooManyRequests, response
	case ProviderUnavailable:
		return http.StatusServiceUnavailable, response
	case ProviderGatewayTimeout:
		return http.StatusGatewayTimeout, response
	case providerHTTPFailure:
		return e.providerStatus, response
	default:
		return http.StatusBadGateway, response
	}
}
