package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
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

var errExtraPaymentJSON = errors.New("extra JSON after payment request")

type paymentStore interface {
	GetPayment(id string) *models.PostPaymentResponse
	SaveSubmission(submission models.PaymentSubmission)
}

type PaymentsHandler struct {
	storage        paymentStore
	providers      bank.Registry
	selectProvider bank.Selector
	waitForRetry   func(context.Context, time.Duration) error
	counters       PaymentCounters
	logger         *slog.Logger
}

func NewPaymentsHandler(storage paymentStore, providers bank.Registry, selectProvider bank.Selector, counters PaymentCounters, logger *slog.Logger) *PaymentsHandler {
	return &PaymentsHandler{
		storage:        storage,
		providers:      providers,
		selectProvider: selectProvider,
		waitForRetry:   waitForRetry,
		counters:       counters,
		logger:         logger,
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
	return h.observe(GetPaymentRoute, func(w http.ResponseWriter, r *http.Request) paymentOutcome {
		payment := h.storage.GetPayment(chi.URLParam(r, "id"))
		if payment == nil {
			writeJSON(w, http.StatusNotFound, models.ErrorResponse{Message: "Payment not found"})
			return paymentOutcome{"failed", "merchant", "payment_not_found"}
		}
		writeJSON(w, http.StatusOK, payment)
		return paymentOutcome{"retrieved", "none", "none"}
	})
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
// @Failure 400 {object} models.RejectedPaymentResponse "Invalid payment request"
// @Failure 500 {object} models.ErrorResponse "The gateway could not prepare the payment request"
// @Failure 503 {object} models.ErrorResponse "The gateway could not obtain a bank decision"
// @Router /api/payments [post]
func (h *PaymentsHandler) PostHandler() http.HandlerFunc {
	return h.observe(PostPaymentRoute, func(w http.ResponseWriter, r *http.Request) paymentOutcome {
		if r.ContentLength > maxPaymentRequestBytes {
			writeRejection(w, http.StatusBadRequest, "Expected one JSON payment request")
			return paymentOutcome{"failed", "merchant", "request_too_large"}
		}
		var request models.PostPaymentRequest
		body := http.MaxBytesReader(w, r.Body, maxPaymentRequestBytes)
		decoder := json.NewDecoder(body)
		err := decoder.Decode(&request)
		if err == nil {
			err = decoder.Decode(new(json.RawMessage))
			if err == io.EOF {
				err = nil
			} else if err == nil {
				err = errExtraPaymentJSON
			}
		}
		if err := r.Context().Err(); err != nil {
			return cancelledPayment(err)
		}
		if err != nil {
			reason := "invalid_json"
			if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
				reason = "request_too_large"
			}
			writeRejection(w, http.StatusBadRequest, "Expected one JSON payment request")
			return paymentOutcome{"failed", "merchant", reason}
		}
		if reason, message := validatePayment(request, time.Now()); reason != "" {
			writeRejection(w, http.StatusBadRequest, message)
			return paymentOutcome{"failed", "merchant", reason}
		}
		providerID := h.selectProvider(*request.CardNumber)
		provider, found := h.providers.Get(providerID)
		if !found {
			return h.writePreparationFailure(w, "provider_not_registered")
		}
		currency := strings.ToUpper(*request.Currency)
		if currencies := provider.Currencies(); !slices.Contains(currencies, currency) {
			writeRejection(w, http.StatusBadRequest, unsupportedCurrencyMessage(currencies))
			return paymentOutcome{"failed", "merchant", "unsupported_currency"}
		}

		id, err := uuid.NewRandom()
		if err != nil {
			return h.writePreparationFailure(w, "payment_id_generation_failed")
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
			h.storage.SaveSubmission(submission)
			if err := r.Context().Err(); err != nil {
				return cancelledPayment(err)
			}
			return h.writeAuthorizationFailure(w, failure, paymentID, providerID)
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
		if authorized {
			return paymentOutcome{"authorized", "none", "none"}
		}
		return paymentOutcome{"declined", "none", "none"}
	})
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

func writeRejection(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, models.RejectedPaymentResponse{PaymentStatus: models.StatusRejected, Message: message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
