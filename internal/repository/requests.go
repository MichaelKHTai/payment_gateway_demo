package repository

import "sync"

type paymentRequestKey struct {
	merchantID string
	requestKey string
}

type RequestsRepository struct {
	mu       sync.RWMutex
	payments map[paymentRequestKey]string
}

func NewRequestsRepository() *RequestsRepository {
	return &RequestsRepository{payments: make(map[paymentRequestKey]string)}
}

func (r *RequestsRepository) GetPaymentID(merchantID, requestKey string) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	paymentID, found := r.payments[paymentRequestKey{merchantID, requestKey}]
	return paymentID, found
}

// Claim stores the proposed payment ID if the key is new and returns the ID associated with the key.
func (r *RequestsRepository) Claim(merchantID, requestKey, paymentID string) (id string, claimed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	key := paymentRequestKey{merchantID, requestKey}
	if existingID, found := r.payments[key]; found {
		return existingID, false
	}
	r.payments[key] = paymentID
	return paymentID, true
}
