package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/cko-recruitment/payment-gateway-challenge-go/docs"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/api"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

//	@title			Payment Gateway Challenge Go
//	@description	Interview challenge for building a Payment Gateway - Go version

//	@host		localhost:8090
//	@BasePath	/

// @securityDefinitions.basic	BasicAuth
func main() {
	providerConfigPath := flag.String("provider-config", "testdata/providers.json", "path to the provider configuration JSON file")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelError}))
	docs.SwaggerInfo.Version = version

	err := run(*providerConfigPath, logger)
	if err != nil {
		logger.Error("Gateway stopped with an error", "error", err.Error())
		os.Exit(1)
	}
}

func run(providerConfigPath string, logger *slog.Logger) error {
	gateway, err := api.New(providerConfigPath, logger)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return gateway.Run(ctx, ":8090")
}
