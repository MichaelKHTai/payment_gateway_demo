package bank

import (
	"context"
	"fmt"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
)

type PaymentRequest struct {
	ReferenceID string
	CardNumber  string
	ExpiryMonth int
	ExpiryYear  int
	Currency    string
	Amount      int
	CVV         string
}

type RecoveryAction uint8

const (
	Stop RecoveryAction = iota
	Retry
	Lookup
)

type BadGatewayReason uint8

const (
	BadGatewayResponse BadGatewayReason = iota
	TransportError
	InvalidResponse
	UnexpectedStatus
)

type AuthorizationFailure struct {
	BadGatewayReason BadGatewayReason
	Error            models.GatewayError
	Action           RecoveryAction
	Diagnostic       models.BankError
}

type LookupStatus uint8

const (
	LookupPending LookupStatus = iota
	LookupNotFound
	LookupAuthorized
	LookupDeclined
)

type Provider interface {
	Currencies() []string
	MaxAttempts() int
	RetryDelay(retryNumber int, failure AuthorizationFailure) time.Duration
	Authorize(context.Context, PaymentRequest) (authorized bool, failure *AuthorizationFailure)
	LookupPayment(ctx context.Context, referenceID string) (LookupStatus, error)
}

type Selector func(cardNumber string) string

// Registry is built at startup and read concurrently by payment handlers.
type Registry struct {
	providers map[string]Provider
}

func (r *Registry) Register(id string, provider Provider) error {
	if _, exists := r.providers[id]; exists {
		return fmt.Errorf("duplicate provider registration for %q", id)
	}
	if provider == nil || provider.MaxAttempts() < 1 {
		return fmt.Errorf("invalid provider registration for %q", id)
	}
	if r.providers == nil {
		r.providers = make(map[string]Provider)
	}
	r.providers[id] = provider
	return nil
}

func (r Registry) Get(id string) (Provider, bool) {
	provider, found := r.providers[id]
	return provider, found
}
