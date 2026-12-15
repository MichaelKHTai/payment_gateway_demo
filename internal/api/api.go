package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/handlers"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/repository"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"golang.org/x/sync/errgroup"
)

type Api struct {
	router *chi.Mux
}

func New() *Api {
	bankClient := bank.NewClient("http://localhost:8080/payments", 5*time.Second)
	return newAPI(handlers.NewPaymentsHandler(repository.NewPaymentsRepository(), bankClient))
}

func newAPI(payments *handlers.PaymentsHandler) *Api {
	a := &Api{router: chi.NewRouter()}
	a.router.Group(func(r chi.Router) {
		r.Use(middleware.Logger)
		r.Get("/ping", a.PingHandler())
		r.Get("/swagger/*", a.SwaggerHandler())
	})
	// The default logger includes the raw URI, which can carry card details.
	a.router.Post("/api/payments", payments.PostHandler())
	a.router.Get("/api/payments/{id}", payments.GetHandler())
	return a
}

func (a *Api) Run(ctx context.Context, addr string) error {
	httpServer := &http.Server{
		Addr:        addr,
		Handler:     a.router,
		BaseContext: func(_ net.Listener) context.Context { return ctx },
	}

	g, ctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		<-ctx.Done()
		fmt.Printf("shutting down HTTP server\n")
		return httpServer.Shutdown(ctx)
	})

	g.Go(func() error {
		fmt.Printf("starting HTTP server on %s\n", addr)
		err := httpServer.ListenAndServe()
		if err != nil && err != http.ErrServerClosed {
			return err
		}

		return nil
	})

	return g.Wait()
}
