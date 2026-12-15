package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

type paymentBank interface {
	Authorize(context.Context, bank.PaymentRequest) (bool, error)
	LookupPayment(context.Context, string) (bank.LookupStatus, error)
}

type PaymentsHandler struct {
	storage      paymentStore
	bank         paymentBank
	waitForRetry func(context.Context, time.Duration) error
}

func NewPaymentsHandler(storage paymentStore, bankClient paymentBank) *PaymentsHandler {
	return &PaymentsHandler{
		storage:      storage,
		bank:         bankClient,
		waitForRetry: waitForRetry,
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
// @Description Expiry months are inclusive in UTC. Currency is normalized to uppercase and must be GBP, USD, or EUR. An amount of zero requests verification.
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

		id, err := uuid.NewRandom()
		if err != nil {
			writeRejection(w, http.StatusInternalServerError, "Could not process payment")
			return
		}
		paymentID := id.String()

		bankRequest := bank.PaymentRequest{
			ReferenceID: paymentID,
			CardNumber:  *request.CardNumber,
			ExpiryDate:  fmt.Sprintf("%02d/%04d", *request.ExpiryMonth, *request.ExpiryYear),
			Currency:    strings.ToUpper(*request.Currency),
			Amount:      *request.Amount,
			CVV:         *request.CVV,
		}
		submission := models.PaymentSubmission{Payment: models.PostPaymentResponse{Id: paymentID}}
		h.storage.SaveSubmission(submission)
		status, responseStatus := h.submitPayment(r.Context(), bankRequest, &submission)
		submission.Payment.PaymentStatus = status
		if responseStatus != http.StatusCreated {
			h.storage.SaveSubmission(submission)
			if r.Context().Err() != nil {
				return
			}
			if status == models.StatusRejected {
				writeRejection(w, responseStatus, "Could not process payment")
				return
			}
			writeDecline(w, responseStatus, "Could not obtain a bank decision")
			return
		}

		paymentType := models.PaymentTypePayment
		if bankRequest.Amount == 0 {
			paymentType = models.PaymentTypeVerification
		}
		payment := models.PostPaymentResponse{
			Id:                 paymentID,
			PaymentStatus:      status,
			Type:               paymentType,
			CardNumberLastFour: strings.Clone(bankRequest.CardNumber[len(bankRequest.CardNumber)-4:]),
			ExpiryMonth:        *request.ExpiryMonth,
			ExpiryYear:         *request.ExpiryYear,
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
	case request.Currency == nil || len(*request.Currency) != 3:
		return "currency must be GBP, USD, or EUR"
	case request.Amount == nil || *request.Amount < 0:
		return "amount must be a non-negative integer in minor units"
	case request.CVV == nil || !isASCIIDigits(*request.CVV, 3, 4):
		return "cvv must contain 3 or 4 digits"
	}

	now = now.UTC()
	if *request.ExpiryYear < now.Year() || *request.ExpiryYear == now.Year() && *request.ExpiryMonth < int(now.Month()) {
		return "card has expired"
	}
	switch strings.ToUpper(*request.Currency) {
	case "GBP", "USD", "EUR":
		return ""
	default:
		return "currency must be GBP, USD, or EUR"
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

func writeDecline(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, models.DeclinedPaymentResponse{PaymentStatus: models.StatusDeclined, Message: message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
