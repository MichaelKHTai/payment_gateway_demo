//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGatewayHTTP(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "payment-gateway")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	build.Dir = ".."
	output, err := build.CombinedOutput()
	require.NoError(t, err, "%s", output)

	t.Run("payments", func(t *testing.T) { testPaymentRoundTrips(t, binary) })
	t.Run("validation", func(t *testing.T) { testPaymentValidation(t, binary) })
	t.Run("unknown payment", func(t *testing.T) { testUnknownPayment(t, binary) })
	t.Run("confirmed duplicate", func(t *testing.T) { testConfirmedDuplicate(t, binary) })
	t.Run("pending duplicate", func(t *testing.T) { testPendingDuplicate(t, binary) })
	t.Run("rate limit recovery", func(t *testing.T) { testRateLimitRecovery(t, binary) })
	t.Run("unavailable bank", func(t *testing.T) { testUnavailableBank(t, binary) })
	t.Run("terminal bank errors", func(t *testing.T) { testTerminalBankErrors(t, binary) })
	t.Run("invalid startup configuration", func(t *testing.T) {
		testInvalidStartupConfiguration(t, binary)
	})
}

type processOutput struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *processOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *processOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

type gatewayProcess struct {
	stdout  processOutput
	stderr  processOutput
	done    chan struct{}
	waitErr error
}

func launchGateway(t *testing.T, binary, config string, exitCode int) *gatewayProcess {
	t.Helper()
	p := &gatewayProcess{done: make(chan struct{})}
	cmd := exec.Command(binary, "-provider-config", config, "-listen-address", "127.0.0.1:0")
	cmd.Stdout = &p.stdout
	cmd.Stderr = &p.stderr
	require.NoError(t, cmd.Start())
	go func() {
		p.waitErr = cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			err := cmd.Process.Signal(syscall.SIGTERM)
			if !errors.Is(err, os.ErrProcessDone) {
				assert.NoError(t, err, "signal gateway")
			}
		}
		select {
		case <-p.done:
		case <-time.After(7 * time.Second):
			t.Error("gateway exceeded the shutdown deadline")
			err := cmd.Process.Kill()
			if !errors.Is(err, os.ErrProcessDone) {
				assert.NoError(t, err, "kill gateway")
			}
			<-p.done
		}
		assert.Equal(t, exitCode, cmd.ProcessState.ExitCode(), "gateway exit status (%v)", p.waitErr)
		if t.Failed() {
			t.Logf("gateway stdout:\n%s\ngateway stderr:\n%s", p.stdout.String(), p.stderr.String())
		}
	})
	return p
}

type gateway struct {
	process *gatewayProcess
	url     string
	client  *http.Client
}

func startGateway(t *testing.T, binary string, bank *bankFixture) *gateway {
	t.Helper()
	config := writeConfig(t, fmt.Sprintf(`{"imposter_bank":{"endpoint":%q}}`, bank.server.URL+"/payments"))
	p := launchGateway(t, binary, config, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var address string
	for {
		line, _, ready := strings.Cut(p.stderr.String(), "\n")
		if ready {
			address = strings.TrimSpace(line)
			require.Regexp(t, `^127\.0\.0\.1:[1-9][0-9]*$`, address)
			break
		}
		select {
		case <-p.done:
			t.Fatalf("gateway exited before reporting an address: %v", p.waitErr)
		case <-ctx.Done():
			t.Fatalf("waiting for gateway listen address: %v", ctx.Err())
		case <-ticker.C:
		}
	}

	client := &http.Client{Transport: &http.Transport{}, Timeout: 8 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	g := &gateway{process: p, url: "http://" + address, client: client}
	result, err := g.send(ctx, http.MethodGet, "/ping", nil)
	require.NoError(t, err, "checking gateway readiness")
	result.expectJSON(t, http.StatusOK, `{"message":"pong"}`)
	return g
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "providers.json")
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	return path
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (g *gateway) send(ctx context.Context, method, path string, body []byte) (response, error) {
	request, err := http.NewRequestWithContext(ctx, method, g.url+path, bytes.NewReader(body))
	if err != nil {
		return response{}, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	result, err := g.client.Do(request)
	if err != nil {
		return response{}, err
	}
	defer result.Body.Close()
	data, err := io.ReadAll(result.Body)
	return response{status: result.StatusCode, header: result.Header, body: data}, err
}

func (g *gateway) request(t *testing.T, method, path string, body []byte) response {
	t.Helper()
	result, err := g.send(t.Context(), method, path, body)
	require.NoError(t, err, "%s %s", method, path)
	return result
}

func (r response) expectJSON(t *testing.T, status int, body string) {
	t.Helper()
	require.Equal(t, status, r.status, "%s", r.body)
	require.Equal(t, "application/json", r.header.Get("Content-Type"))
	require.JSONEq(t, body, string(r.body))
}

func encodeJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	require.NoError(t, err)
	return body
}

type bankRequest struct {
	ReferenceID string `json:"reference_id"`
	CardNumber  string `json:"card_number"`
	ExpiryDate  string `json:"expiry_date"`
	Currency    string `json:"currency"`
	Amount      int    `json:"amount"`
	CVV         string `json:"cvv"`
}

type bankFixture struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests []bankRequest
}

func startBank(t *testing.T, respond func(http.ResponseWriter, *http.Request, int)) *bankFixture {
	t.Helper()
	bank := &bankFixture{}
	bank.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payment bankRequest
		err := json.NewDecoder(r.Body).Decode(&payment)
		if !assert.NoError(t, err, "decode bank request") {
			http.Error(w, "invalid bank request", http.StatusBadRequest)
			return
		}
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/payments", r.URL.Path)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		bank.mu.Lock()
		bank.requests = append(bank.requests, payment)
		attempt := len(bank.requests)
		bank.mu.Unlock()
		respond(w, r, attempt)
	}))
	t.Cleanup(bank.server.Close)
	return bank
}

func (b *bankFixture) recordedRequests() []bankRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]bankRequest(nil), b.requests...)
}

type bankReply struct {
	status int
	body   string
}

func (r bankReply) write(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(r.status)
	fmt.Fprint(w, r.body)
}

func scriptBank(t *testing.T, replies ...bankReply) *bankFixture {
	t.Helper()
	return startBank(t, func(w http.ResponseWriter, _ *http.Request, attempt int) {
		replies[min(attempt, len(replies))-1].write(w)
	})
}

func testInvalidStartupConfiguration(t *testing.T, binary string) {
	for _, tc := range []struct {
		name    string
		message string
	}{
		{"missing file", "open provider configuration"},
		{"invalid endpoint", `invalid endpoint for provider "imposter_bank"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := filepath.Join(t.TempDir(), "missing.json")
			if tc.name == "invalid endpoint" {
				config = writeConfig(t, `{"imposter_bank":{"endpoint":"invalid-endpoint"}}`)
			}
			p := launchGateway(t, binary, config, 1)
			select {
			case <-p.done:
			case <-time.After(10 * time.Second):
				t.Fatal("gateway did not exit after invalid configuration")
			}
			var log struct {
				Level   string `json:"level"`
				Message string `json:"msg"`
				Error   string `json:"error"`
			}
			require.NoError(t, json.Unmarshal([]byte(p.stdout.String()), &log))
			assert.Equal(t, "ERROR", log.Level)
			assert.Equal(t, "Gateway stopped with an error", log.Message)
			assert.Contains(t, log.Error, tc.message)
			assert.NotContains(t, log.Error, "invalid-endpoint")
			assert.Empty(t, p.stderr.String())
		})
	}
}
