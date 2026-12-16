package imposter

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestAuthorizeRejectsInvalidEndpoint(t *testing.T) {
	for _, tc := range []struct{ name, endpoint string }{
		{"malformed URL", "http://["},
		{"missing host", "https:///payments"},
		{"unsupported scheme", "ftp://bank.example/payments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(tc.endpoint, 0)
			client.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Fatal("authorization sent a request to an invalid endpoint")
				return nil, nil
			})

			authorized, failure := client.Authorize(context.Background(), bank.PaymentRequest{})
			assert.False(t, authorized)
			require.NotNil(t, failure)
			assert.Equal(t, models.PaymentPreparationFailed, failure.Error.Code)
			assert.Equal(t, bank.Stop, failure.Action)
			assert.Empty(t, failure.Diagnostic)
		})
	}
}

func TestAuthorizeResponseSizeLimit(t *testing.T) {
	const decision = `{"authorized":true}`
	for _, tc := range []struct {
		name       string
		size       int
		authorized bool
		failure    *bank.AuthorizationFailure
	}{
		{"at the limit", maxResponseBytes, true, nil},
		{"above the limit", maxResponseBytes + 1, false, &bank.AuthorizationFailure{
			BadGatewayReason: bank.InvalidResponse,
			Error:            models.GatewayError{Code: models.ProviderBadGateway},
			Action:           bank.Stop,
			Diagnostic:       models.BankError{HTTPStatus: http.StatusOK},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := decision + strings.Repeat(" ", tc.size-len(decision))
			client := NewClient("https://bank.example/payments", 0)
			client.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})

			authorized, failure := client.Authorize(context.Background(), bank.PaymentRequest{})
			assert.Equal(t, tc.authorized, authorized)
			assert.Equal(t, tc.failure, failure)
		})
	}
}

func TestAuthorizeTransportErrors(t *testing.T) {
	canceledContext, cancel := context.WithCancel(context.Background())
	cancel()

	for _, tc := range []struct {
		name   string
		ctx    context.Context
		err    error
		code   models.GatewayErrorCode
		action bank.RecoveryAction
	}{
		{"transport timeout", context.Background(), os.ErrDeadlineExceeded, models.ProviderTimeout, bank.Retry},
		{"canceled caller", canceledContext, os.ErrDeadlineExceeded, models.ProviderBadGateway, bank.Stop},
		{"other transport error", context.Background(), errors.New("connection closed"), models.ProviderBadGateway, bank.Stop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient("https://bank.example/payments", 0)
			client.http.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
				assert.Equal(t, tc.ctx.Err(), request.Context().Err())
				return nil, tc.err
			})

			authorized, failure := client.Authorize(tc.ctx, bank.PaymentRequest{})
			assert.False(t, authorized)
			require.NotNil(t, failure)
			assert.Equal(t, tc.code, failure.Error.Code)
			assert.Equal(t, tc.action, failure.Action)
			assert.Empty(t, failure.Diagnostic)
		})
	}
}
