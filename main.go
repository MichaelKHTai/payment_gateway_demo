package main

import (
	"context"
	"flag"
	"fmt"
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

	fmt.Printf("version %s, commit %s, built at %s\n", version, commit, date)
	docs.SwaggerInfo.Version = version

	err := run(*providerConfigPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fatal API error: %v\n", err)
		os.Exit(1)
	}
}

func run(providerConfigPath string) error {
	gateway, err := api.New(providerConfigPath)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		// graceful shutdown
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt, syscall.SIGTERM)
		<-c
		fmt.Printf("sigterm/interrupt signal\n")
		cancel()
	}()

	defer func() {
		// recover after panic
		if x := recover(); x != nil {
			fmt.Printf("run time panic:\n%v\n", x)
			panic(x)
		}
	}()

	return gateway.Run(ctx, ":8090")
}
