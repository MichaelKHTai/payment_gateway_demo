package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const maxPaymentRequestBytes = 64 << 10

type paymentStore interface {
	GetPayment(id string) *models.PostPaymentResponse
	SaveSubmission(submission models.PaymentSubmission)
}

type PaymentsHandler struct {
	storage        paymentStore
	providers      bank.Registry
	selectProvider bank.Selector
	waitForRetry   func(context.Context, time.Duration) error
}

func NewPaymentsHandler(storage paymentStore, providers bank.Registry, selectProvider bank.Selector) *PaymentsHandler {
	return &PaymentsHandler{
		storage:        storage,
		providers:      providers,
		selectProvider: selectProvider,
		waitForRetry:   waitForRetry,
	}
}

// GetHandler retrieves a confirmed payment or verification by its gateway ID.
//
// @Summary Retrieve a payment or verification
// @Tags payments
// @Produce json
// @Param id path string true "Gateway payment ID"
// @Success 200 {object} models.PostPaymentResponse
// @Failure 404 {object} models.ErrorResponse "Unknown payment ID"
// @Router /api/payments/{id} [get]
func (h *PaymentsHandler) GetHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		payment := h.storage.GetPayment(chi.URLParam(r, "id"))
		if payment == nil {
			writeJSON(w, http.StatusNotFound, models.ErrorResponse{Message: "Payment not found"})
			return
		}
		writeJSON(w, http.StatusOK, payment)
	}
}

// PostHandler validates card details and stores the acquiring bank's decision.
//
// @Summary Process a payment or zero-amount verification
// @Description Expiry months are inclusive in UTC. Currency is normalized to uppercase and must be supported by the provider selected by the gateway. Imposter Bank supports GBP, USD, and EUR. An amount of zero requests verification.
// @Tags payments
// @Accept json
// @Produce json
// @Param payment body models.PostPaymentRequest true "Payment request"
// @Success 201 {object} models.PostPaymentResponse "Authorized or declined"
// @Failure 400 {object} models.PaymentErrorResponse "Gateway validation failure or bank error"
// @Failure 408 {object} models.DeclinedPaymentResponse "Bank timeout"
// @Failure 429 {object} models.DeclinedPaymentResponse "Bank rate limit"
// @Failure 500 {object} models.PaymentErrorResponse "Gateway rejection or bank error"
// @Failure 502 {object} models.DeclinedPaymentResponse "The bank did not provide a valid decision"
// @Failure 503 {object} models.DeclinedPaymentResponse "Bank unavailable"
// @Failure 504 {object} models.DeclinedPaymentResponse "Bank upstream timeout"
// @Failure default {object} models.DeclinedPaymentResponse "Other bank error"
// @Router /api/payments [post]
func (h *PaymentsHandler) PostHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request models.PostPaymentRequest
		body := http.MaxBytesReader(w, r.Body, maxPaymentRequestBytes)
		decoder := json.NewDecoder(body)
		if err := decoder.Decode(&request); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
			writeRejection(w, http.StatusBadRequest, "Expected one JSON payment request")
			return
		}
		if message := validatePayment(request, time.Now()); message != "" {
			writeRejection(w, http.StatusBadRequest, message)
			return
		}
		providerID := h.selectProvider(*request.CardNumber)
		provider, found := h.providers.Get(providerID)
		if !found {
			writePreparationFailure(w)
			return
		}
		currency := strings.ToUpper(*request.Currency)
		if currencies := provider.Currencies(); !slices.Contains(currencies, currency) {
			writeRejection(w, http.StatusBadRequest, unsupportedCurrencyMessage(currencies))
			return
		}

		id, err := uuid.NewRandom()
		if err != nil {
			writePreparationFailure(w)
			return
		}
		paymentID := id.String()

		bankRequest := bank.PaymentRequest{
			ReferenceID: paymentID,
			CardNumber:  *request.CardNumber,
			ExpiryMonth: *request.ExpiryMonth,
			ExpiryYear:  *request.ExpiryYear,
			Currency:    currency,
			Amount:      *request.Amount,
			CVV:         *request.CVV,
		}
		submission := models.PaymentSubmission{
			Payment:    models.PostPaymentResponse{Id: paymentID},
			ProviderID: providerID,
		}
		h.storage.SaveSubmission(submission)
		authorized, failure := h.submitPayment(r.Context(), provider, bankRequest, &submission)
		if failure != nil {
			status, response := failure.Response()
			submission.Payment.PaymentStatus = response.PaymentStatus
			h.storage.SaveSubmission(submission)
			if r.Context().Err() == nil {
				writeJSON(w, status, response)
			}
			return
		}

		paymentType := models.PaymentTypePayment
		if bankRequest.Amount == 0 {
			paymentType = models.PaymentTypeVerification
		}
		payment := models.PostPaymentResponse{
			Id:                 paymentID,
			PaymentStatus:      bankDecision(authorized),
			Type:               paymentType,
			CardNumberLastFour: strings.Clone(bankRequest.CardNumber[len(bankRequest.CardNumber)-4:]),
			ExpiryMonth:        bankRequest.ExpiryMonth,
			ExpiryYear:         bankRequest.ExpiryYear,
			Currency:           bankRequest.Currency,
			Amount:             bankRequest.Amount,
		}
		submission.Payment = payment
		submission.Confirmed = true
		h.storage.SaveSubmission(submission)
		writeJSON(w, http.StatusCreated, payment)
	}
}

func validatePayment(request models.PostPaymentRequest, now time.Time) string {
	switch {
	case request.CardNumber == nil || !isASCIIDigits(*request.CardNumber, 14, 19):
		return "card_number must contain 14 to 19 digits"
	case request.ExpiryMonth == nil || *request.ExpiryMonth < 1 || *request.ExpiryMonth > 12:
		return "expiry_month must be between 1 and 12"
	case request.ExpiryYear == nil:
		return "expiry_year is required"
	case request.Currency == nil || !isCurrencyCode(*request.Currency):
		return "currency must contain 3 ASCII letters"
	case request.Amount == nil || *request.Amount < 0:
		return "amount must be a non-negative integer in minor units"
	case request.CVV == nil || !isASCIIDigits(*request.CVV, 3, 4):
		return "cvv must contain 3 or 4 digits"
	}

	now = now.UTC()
	if *request.ExpiryYear < now.Year() || *request.ExpiryYear == now.Year() && *request.ExpiryMonth < int(now.Month()) {
		return "card has expired"
	}
	return ""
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

func writeRejection(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, models.RejectedPaymentResponse{PaymentStatus: models.StatusRejected, Message: message})
}

func writePreparationFailure(w http.ResponseWriter) {
	status, response := (models.GatewayError{Code: models.PaymentPreparationFailed}).Response()
	writeJSON(w, status, response)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
