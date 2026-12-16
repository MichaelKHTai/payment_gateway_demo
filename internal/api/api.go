package api

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank/imposter"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/handlers"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/repository"
	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/errgroup"
)

type Api struct {
	router *chi.Mux
	logger *slog.Logger
}

func New(providerConfigPath string, logger *slog.Logger) (*Api, error) {
	providers, err := loadProviders(providerConfigPath, map[string]providerFactory{
		imposter.ID: func(config providerConfig) (bank.Provider, error) {
			return imposter.NewClient(config.Endpoint, 5*time.Second), nil
		},
	})
	if err != nil {
		return nil, err
	}
	counters := newPaymentCounters()
	payments := handlers.NewPaymentsHandler(repository.NewPaymentsRepository(), repository.NewRequestsRepository(), providers, selectProvider, counters, logger)
	return newAPI(payments, counters, logger), nil
}

func selectProvider(_ string) string {
	return imposter.ID
}

func newAPI(payments *handlers.PaymentsHandler, counters *paymentCounters, logger *slog.Logger) *Api {
	a := &Api{router: chi.NewRouter(), logger: logger}
	a.router.Get("/ping", a.PingHandler())
	a.router.Get("/swagger/*", a.SwaggerHandler())
	a.router.Get("/metrics", counters.ServeHTTP)
	a.router.Post("/api/payments", payments.PostHandler())
	a.router.Get("/api/payments/{id}", payments.GetHandler())
	return a
}

// net/http diagnostics can contain panic values, stack traces or request data.
type serverErrorWriter struct{ logger *slog.Logger }

func (w serverErrorWriter) Write(p []byte) (int, error) {
	if w.logger != nil {
		w.logger.Error("HTTP server reported an error")
	}
	return len(p), nil
}

func (a *Api) Run(ctx context.Context, addr string) error {
	httpServer := &http.Server{
		Addr:        addr,
		Handler:     a.router,
		ErrorLog:    log.New(serverErrorWriter{a.logger}, "", 0),
		BaseContext: func(_ net.Listener) context.Context { return ctx },
	}

	g, ctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shut down HTTP server: %w", err)
		}
		return nil
	})

	g.Go(func() error {
		err := httpServer.ListenAndServe()
		if err != nil && err != http.ErrServerClosed {
			return fmt.Errorf("listen and serve HTTP: %w", err)
		}

		return nil
	})

	return g.Wait()
}
