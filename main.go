package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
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
	listenAddress := flag.String("listen-address", ":8090", "HTTP listen address (port 0 prints the bound address to stderr)")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelError}))
	docs.SwaggerInfo.Version = version

	err := run(*providerConfigPath, *listenAddress, logger)
	if err != nil {
		logger.Error("Gateway stopped with an error", "error", err.Error())
		os.Exit(1)
	}
}

func run(providerConfigPath, listenAddress string, logger *slog.Logger) error {
	gateway, err := api.New(providerConfigPath, logger)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return fmt.Errorf("listen for HTTP: %w", err)
	}
	defer listener.Close()

	if _, port, _ := net.SplitHostPort(listenAddress); port == "0" {
		if _, err := fmt.Fprintln(os.Stderr, listener.Addr()); err != nil {
			return fmt.Errorf("report HTTP listen address: %w", err)
		}
	}
	return gateway.Run(ctx, listener)
}
