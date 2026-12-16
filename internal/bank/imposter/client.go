package imposter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
)

const ID = "imposter_bank"

const maxResponseBytes = 64 << 10

var retryDelays = [...]time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}

type paymentRequest struct {
	ReferenceID string `json:"reference_id"`
	CardNumber  string `json:"card_number"`
	ExpiryDate  string `json:"expiry_date"`
	Currency    string `json:"currency"`
	Amount      int    `json:"amount"`
	CVV         string `json:"cvv"`
}

type Client struct {
	url  string
	http *http.Client
}

func NewClient(url string, timeout time.Duration) *Client {
	return &Client{
		url: url,
		http: &http.Client{
			Timeout: timeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (*Client) Currencies() []string {
	return []string{"GBP", "USD", "EUR"}
}

func (*Client) MaxAttempts() int {
	return len(retryDelays) + 1
}

func (*Client) RetryDelay(retryNumber int, _ bank.AuthorizationFailure) time.Duration {
	return retryDelays[retryNumber-1]
}

func (c *Client) Authorize(ctx context.Context, payment bank.PaymentRequest) (bool, *bank.AuthorizationFailure) {
	wirePayment := paymentRequest{
		ReferenceID: payment.ReferenceID,
		CardNumber:  payment.CardNumber,
		ExpiryDate:  fmt.Sprintf("%02d/%04d", payment.ExpiryMonth, payment.ExpiryYear),
		Currency:    payment.Currency,
		Amount:      payment.Amount,
		CVV:         payment.CVV,
	}
	body, err := json.Marshal(wirePayment)
	if err != nil {
		return false, requestSetupFailure()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil || req.URL.Hostname() == "" || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return false, requestSetupFailure()
	}
	req.Header.Set("Content-Type", "application/json")

	response, err := c.http.Do(req)
	if err != nil {
		return false, transportFailure(ctx, err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if response.StatusCode != http.StatusOK {
		failure := responseFailure(response.StatusCode)
		if err == nil {
			failure.Diagnostic.Body = wirePayment.retainErrorBody(responseBody)
		}
		return false, failure
	}
	if err != nil {
		failure := transportFailure(ctx, err)
		failure.Diagnostic.HTTPStatus = response.StatusCode
		return false, failure
	}
	var decision struct {
		Authorized *bool `json:"authorized"`
	}
	if len(responseBody) > maxResponseBytes || json.Unmarshal(responseBody, &decision) != nil || decision.Authorized == nil {
		failure := responseFailure(response.StatusCode)
		failure.Diagnostic.Body = wirePayment.retainErrorBody(responseBody)
		return false, failure
	}
	return *decision.Authorized, nil
}

// LookupPayment stands in for a provider lookup by the gateway's reference ID.
func (*Client) LookupPayment(ctx context.Context, _ string) (bank.LookupStatus, error) {
	if err := ctx.Err(); err != nil {
		return bank.LookupPending, err
	}
	return bank.LookupNotFound, nil
}

func requestSetupFailure() *bank.AuthorizationFailure {
	return &bank.AuthorizationFailure{Error: models.GatewayError{Code: models.PaymentPreparationFailed}}
}

func transportFailure(ctx context.Context, err error) *bank.AuthorizationFailure {
	var networkError net.Error
	if ctx.Err() == nil && errors.As(err, &networkError) && networkError.Timeout() {
		return &bank.AuthorizationFailure{Error: models.GatewayError{Code: models.ProviderTimeout}, Action: bank.Retry}
	}
	return &bank.AuthorizationFailure{Error: models.GatewayError{Code: models.ProviderBadGateway}, BadGatewayReason: bank.TransportError}
}

func responseFailure(status int) *bank.AuthorizationFailure {
	failure := &bank.AuthorizationFailure{Diagnostic: models.BankError{HTTPStatus: status}}
	switch status {
	case http.StatusRequestTimeout:
		failure.Error.Code, failure.Action = models.ProviderTimeout, bank.Retry
	case http.StatusTooManyRequests:
		failure.Error.Code, failure.Action = models.ProviderRateLimited, bank.Retry
	case http.StatusUnauthorized, http.StatusForbidden:
		failure.Error.Code = models.ProviderAuthenticationFailed
	case http.StatusBadGateway:
		failure.Error.Code, failure.Action = models.ProviderBadGateway, bank.Lookup
	case http.StatusServiceUnavailable:
		failure.Error.Code, failure.Action = models.ProviderUnavailable, bank.Lookup
	case http.StatusGatewayTimeout:
		failure.Error.Code, failure.Action = models.ProviderTimeout, bank.Lookup
	case http.StatusOK:
		failure.Error.Code, failure.BadGatewayReason = models.ProviderBadGateway, bank.InvalidResponse
	default:
		failure.Error.Code, failure.BadGatewayReason = models.ProviderBadGateway, bank.UnexpectedStatus
	}
	return failure
}
