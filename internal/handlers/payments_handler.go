package handlers

import (
	"context"
	"encoding/json"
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

type paymentStore interface {
	GetPayment(id string) *models.PostPaymentResponse
	SaveSubmission(submission models.PaymentSubmission)
}

type requestStore interface {
	GetPaymentID(merchantID, requestKey string) (string, bool)
	Claim(merchantID, requestKey, paymentID string) (id string, claimed bool)
}

type PaymentsHandler struct {
	storage        paymentStore
	requests       requestStore
	providers      bank.Registry
	selectProvider bank.Selector
	waitForRetry   func(context.Context, time.Duration) error
	counters       PaymentCounters
	logger         *slog.Logger
}

func NewPaymentsHandler(storage paymentStore, requests requestStore, providers bank.Registry, selectProvider bank.Selector, counters PaymentCounters, logger *slog.Logger) *PaymentsHandler {
	return &PaymentsHandler{
		storage:        storage,
		requests:       requests,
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
// @Failure 404 {object} models.ErrorResponse "Unknown payment ID or bank decision still pending or unresolved"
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
// @Description Provide a new request_key for each intended payment and reuse it with the same merchant_id on retries. Both fields are nonblank and case-sensitive. A duplicate returns the original payment ID, which can be used to retrieve a confirmed bank decision.
// @Tags payments
// @Accept json
// @Produce json
// @Param payment body models.PostPaymentRequest true "Payment request"
// @Success 201 {object} models.PostPaymentResponse "Authorized or declined"
// @Failure 400 {object} models.RejectedPaymentResponse "Invalid payment request"
// @Failure 409 {object} models.DuplicatePaymentResponse "Duplicate payment request with the original payment ID"
// @Failure 500 {object} models.ErrorResponse "The gateway could not prepare the payment request"
// @Failure 503 {object} models.ErrorResponse "The gateway could not obtain a bank decision"
// @Router /api/payments [post]
func (h *PaymentsHandler) PostHandler() http.HandlerFunc {
	return h.observe(PostPaymentRoute, func(w http.ResponseWriter, r *http.Request) paymentOutcome {
		// Decode the JSON body and check for cancellation.
		request, reason := decodePaymentRequest(w, r)
		if err := r.Context().Err(); err != nil {
			return cancelledPayment(err)
		}
		if reason != "" {
			writeRejection(w, http.StatusBadRequest, "Expected one JSON payment request")
			return paymentOutcome{"failed", "merchant", reason}
		}
		if reason, message := validateRequestIdentity(request); reason != "" {
			writeRejection(w, http.StatusBadRequest, message)
			return paymentOutcome{"failed", "merchant", reason}
		}
		if paymentID, found := h.requests.GetPaymentID(request.MerchantID, request.RequestKey); found {
			return writeDuplicatePayment(w, paymentID)
		}

		// Validate the payment fields.
		if reason, message := validatePayment(request, time.Now()); reason != "" {
			writeRejection(w, http.StatusBadRequest, message)
			return paymentOutcome{"failed", "merchant", reason}
		}

		// Select the bank provider and check currency support.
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

		// Claim the request before saving the submission and calling the bank.
		id, err := uuid.NewRandom()
		if err != nil {
			return h.writePreparationFailure(w, "payment_id_generation_failed")
		}
		paymentID := id.String()
		if err := r.Context().Err(); err != nil {
			return cancelledPayment(err)
		}
		if existingID, claimed := h.requests.Claim(request.MerchantID, request.RequestKey, paymentID); !claimed {
			return writeDuplicatePayment(w, existingID)
		}

		bankRequest := bank.PaymentRequest{
			ReferenceID: paymentID,
			CardNumber:  *request.CardNumber,
			ExpiryMonth: *request.ExpiryMonth,
			ExpiryYear:  *request.ExpiryYear,
			Currency:    currency,
			Amount:      *request.Amount,
			CVV:         *request.CVV,
		}

		// Save the submission before calling the bank.
		submission := models.PaymentSubmission{
			Payment:    models.PostPaymentResponse{Id: paymentID},
			ProviderID: providerID,
		}
		h.storage.SaveSubmission(submission)

		// Request a bank decision and save any terminal failure.
		authorized, failure := h.submitPayment(r.Context(), provider, bankRequest, &submission)
		if failure != nil {
			h.storage.SaveSubmission(submission)
			if err := r.Context().Err(); err != nil {
				return cancelledPayment(err)
			}
			return h.writeAuthorizationFailure(w, failure, paymentID, providerID)
		}

		// Store the confirmed decision and return it to the merchant.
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

func writeDuplicatePayment(w http.ResponseWriter, paymentID string) paymentOutcome {
	writeJSON(w, http.StatusConflict, models.DuplicatePaymentResponse{ID: paymentID, Message: "Duplicate payment request"})
	return paymentOutcome{"failed", "merchant", "duplicate_request"}
}

func writeRejection(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, models.RejectedPaymentResponse{PaymentStatus: models.StatusRejected, Message: message})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
