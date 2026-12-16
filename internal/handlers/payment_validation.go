package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
)

const maxPaymentRequestBytes = 64 << 10

func decodePaymentRequest(w http.ResponseWriter, r *http.Request) (models.PostPaymentRequest, string) {
	var request models.PostPaymentRequest
	if r.ContentLength > maxPaymentRequestBytes {
		return request, "request_too_large"
	}

	body := http.MaxBytesReader(w, r.Body, maxPaymentRequestBytes)
	decoder := json.NewDecoder(body)
	err := decoder.Decode(&request)
	if err == nil {
		err = decoder.Decode(new(json.RawMessage))
		if err == io.EOF {
			return request, ""
		}
	}
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		return models.PostPaymentRequest{}, "request_too_large"
	}
	return models.PostPaymentRequest{}, "invalid_json"
}

func validateRequestIdentity(request models.PostPaymentRequest) (reason, message string) {
	switch {
	case strings.TrimSpace(request.MerchantID) == "":
		return "invalid_merchant_id", "merchant_id must be a nonblank string"
	case strings.TrimSpace(request.RequestKey) == "":
		return "invalid_request_key", "request_key must be a nonblank string"
	default:
		return "", ""
	}
}

func validatePayment(request models.PostPaymentRequest, now time.Time) (reason, message string) {
	switch {
	case request.CardNumber == nil || !isASCIIDigits(*request.CardNumber, 14, 19):
		return "invalid_card_number", "card_number must contain 14 to 19 digits"
	case request.ExpiryMonth == nil || *request.ExpiryMonth < 1 || *request.ExpiryMonth > 12:
		return "invalid_expiry_month", "expiry_month must be between 1 and 12"
	case request.ExpiryYear == nil:
		return "missing_expiry_year", "expiry_year is required"
	case request.Currency == nil || !isCurrencyCode(*request.Currency):
		return "invalid_currency", "currency must contain 3 ASCII letters"
	case request.Amount == nil || *request.Amount < 0:
		return "invalid_amount", "amount must be a non-negative integer in minor units"
	case request.CVV == nil || !isASCIIDigits(*request.CVV, 3, 4):
		return "invalid_cvv", "cvv must contain 3 or 4 digits"
	}

	now = now.UTC()
	if *request.ExpiryYear < now.Year() || *request.ExpiryYear == now.Year() && *request.ExpiryMonth < int(now.Month()) {
		return "card_expired", "card has expired"
	}
	return "", ""
}

func isCurrencyCode(value string) bool {
	if len(value) != 3 {
		return false
	}
	for i := 0; i < len(value); i++ {
		letter := value[i]
		if (letter < 'a' || letter > 'z') && (letter < 'A' || letter > 'Z') {
			return false
		}
	}
	return true
}

func unsupportedCurrencyMessage(currencies []string) string {
	switch len(currencies) {
	case 0:
		return "currency is unsupported by the selected provider"
	case 1:
		return "currency must be " + currencies[0]
	case 2:
		return "currency must be " + strings.Join(currencies, " or ")
	default:
		last := len(currencies) - 1
		return "currency must be " + strings.Join(currencies[:last], ", ") + ", or " + currencies[last]
	}
}

func isASCIIDigits(value string, minLength, maxLength int) bool {
	if len(value) < minLength || len(value) > maxLength {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}
