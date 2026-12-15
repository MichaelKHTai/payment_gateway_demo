package repository

import (
	"slices"
	"sync"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
)

type PaymentsRepository struct {
	mu          sync.RWMutex
	submissions map[string]models.PaymentSubmission
}

func NewPaymentsRepository() *PaymentsRepository {
	return &PaymentsRepository{
		submissions: make(map[string]models.PaymentSubmission),
	}
}

func (ps *PaymentsRepository) GetPayment(id string) *models.PostPaymentResponse {
	ps.mu.RLock()
	defer ps.mu.RUnlock()

	submission, ok := ps.submissions[id]
	if !ok || !submission.Confirmed {
		return nil
	}
	return &submission.Payment
}

func (ps *PaymentsRepository) AddPayment(payment models.PostPaymentResponse) {
	ps.SaveSubmission(models.PaymentSubmission{Payment: payment, Confirmed: true})
}

func (ps *PaymentsRepository) SaveSubmission(submission models.PaymentSubmission) {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	id := submission.Payment.Id
	if ps.submissions[id].Confirmed {
		return
	}
	if ps.submissions == nil {
		ps.submissions = make(map[string]models.PaymentSubmission)
	}
	submission.BankErrors = slices.Clone(submission.BankErrors)
	ps.submissions[id] = submission
}

func (ps *PaymentsRepository) GetSubmission(id string) *models.PaymentSubmission {
	ps.mu.RLock()
	defer ps.mu.RUnlock()

	submission, ok := ps.submissions[id]
	if !ok {
		return nil
	}
	submission.BankErrors = slices.Clone(submission.BankErrors)
	return &submission
}
