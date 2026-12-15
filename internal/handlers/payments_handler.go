package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/go-chi/chi/v5"
)

const maxPaymentRequestBytes = 64 << 10

type paymentStore interface {
	GetPayment(id string) *models.PostPaymentResponse
	AddPayment(payment models.PostPaymentResponse)
}

type PaymentsHandler struct {
	storage paymentStore
	bank    *bank.Client
}

func NewPaymentsHandler(storage paymentStore, bankClient *bank.Client) *PaymentsHandler {
	return &PaymentsHandler{
		storage: storage,
		bank:    bankClient,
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
// @Failure 400 {object} models.RejectedPaymentResponse "Invalid payment request"
// @Failure 500 {object} models.ErrorResponse "Gateway error"
// @Failure 502 {object} models.ErrorResponse "The bank did not provide a valid decision"
// @Router /api/payments [post]
func (h *PaymentsHandler) PostHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request models.PostPaymentRequest
		body := http.MaxBytesReader(w, r.Body, maxPaymentRequestBytes)
		decoder := json.NewDecoder(body)
		if err := decoder.Decode(&request); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
			writeRejection(w, "Expected one JSON payment request")
			return
		}
		if message := validatePayment(request, time.Now()); message != "" {
			writeRejection(w, message)
			return
		}

		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			writeJSON(w, http.StatusInternalServerError, models.ErrorResponse{Message: "Could not process payment"})
			return
		}

		bankRequest := bank.PaymentRequest{
			CardNumber: *request.CardNumber,
			ExpiryDate: fmt.Sprintf("%02d/%04d", *request.ExpiryMonth, *request.ExpiryYear),
			Currency:   strings.ToUpper(*request.Currency),
			Amount:     *request.Amount,
			CVV:        *request.CVV,
		}
		authorized, err := h.bank.Authorize(r.Context(), bankRequest)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, models.ErrorResponse{Message: "Could not obtain a bank decision"})
			return
		}

		status := models.StatusDeclined
		if authorized {
			status = models.StatusAuthorized
		}
		paymentType := models.PaymentTypePayment
		if bankRequest.Amount == 0 {
			paymentType = models.PaymentTypeVerification
		}
		payment := models.PostPaymentResponse{
			Id:                 hex.EncodeToString(id[:]),
			PaymentStatus:      status,
			Type:               paymentType,
			CardNumberLastFour: bankRequest.CardNumber[len(bankRequest.CardNumber)-4:],
			ExpiryMonth:        *request.ExpiryMonth,
			ExpiryYear:         *request.ExpiryYear,
			Currency:           bankRequest.Currency,
			Amount:             bankRequest.Amount,
		}
		h.storage.AddPayment(payment)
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

func writeRejection(w http.ResponseWriter, message string) {
	writeJSON(w, http.StatusBadRequest, models.RejectedPaymentResponse{PaymentStatus: models.StatusRejected, Message: message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
