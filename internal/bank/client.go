package bank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const maxResponseBytes = 64 << 10

var ErrRequestSetup = errors.New("could not prepare the bank payment request")

type PaymentRequest struct {
	ReferenceID string `json:"reference_id"`
	CardNumber  string `json:"card_number"`
	ExpiryDate  string `json:"expiry_date"`
	Currency    string `json:"currency"`
	Amount      int    `json:"amount"`
	CVV         string `json:"cvv"`
}

type ResponseError struct {
	StatusCode int
	Body       string
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("unexpected bank response (HTTP %d)", e.StatusCode)
}

type LookupStatus uint8

const (
	LookupPending LookupStatus = iota
	LookupNotFound
	LookupAuthorized
	LookupDeclined
)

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

func (c *Client) Authorize(ctx context.Context, payment PaymentRequest) (bool, error) {
	body, err := json.Marshal(payment)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrRequestSetup, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrRequestSetup, err)
	}
	if req.URL.Hostname() == "" || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return false, ErrRequestSetup
	}
	req.Header.Set("Content-Type", "application/json")

	response, err := c.http.Do(req)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if response.StatusCode != http.StatusOK {
		responseError := &ResponseError{StatusCode: response.StatusCode}
		if err == nil {
			responseError.Body = payment.retainErrorBody(responseBody)
		}
		return false, responseError
	}
	if err != nil {
		return false, err
	}
	var decision struct {
		Authorized *bool `json:"authorized"`
	}
	if len(responseBody) > maxResponseBytes || json.Unmarshal(responseBody, &decision) != nil || decision.Authorized == nil {
		return false, &ResponseError{StatusCode: response.StatusCode, Body: payment.retainErrorBody(responseBody)}
	}
	return *decision.Authorized, nil
}

// LookupPayment stands in for a provider lookup by the gateway's reference ID.
func (c *Client) LookupPayment(_ context.Context, _ string) (LookupStatus, error) {
	return LookupNotFound, nil
}
