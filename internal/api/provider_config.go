package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"

	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank"
	"github.com/cko-recruitment/payment-gateway-challenge-go/internal/bank/imposter"
)

type providerConfig struct {
	Endpoint    string            `json:"endpoint"`
	Credentials map[string]string `json:"credentials"`
}

// Factories validate provider-specific settings. Their errors name settings
// without including any values from the Secret file.
type providerFactory func(providerConfig) (bank.Provider, error)

func loadProviders(path string, factories map[string]providerFactory) (bank.Registry, error) {
	var providers bank.Registry
	file, err := os.Open(path)
	if err != nil {
		if pathError, ok := errors.AsType[*os.PathError](err); ok {
			err = pathError.Err
		}
		return providers, fmt.Errorf("open provider configuration: %w", err)
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return providers, fmt.Errorf("provider configuration must be a JSON object keyed by provider ID")
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return providers, fmt.Errorf("invalid provider ID in configuration")
		}
		id, ok := token.(string)
		factory, registered := factories[id]
		if !ok || !registered {
			return providers, fmt.Errorf("unknown provider ID in configuration")
		}
		if _, exists := providers.Get(id); exists {
			return providers, fmt.Errorf("duplicate configuration for provider %q", id)
		}
		var config providerConfig
		if err := decoder.Decode(&config); err != nil {
			return providers, fmt.Errorf("invalid endpoint or credentials configuration for provider %q", id)
		}
		endpoint, err := url.Parse(config.Endpoint)
		if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.User != nil || endpoint.Fragment != "" {
			return providers, fmt.Errorf("invalid endpoint for provider %q", id)
		}
		provider, err := factory(config)
		if err != nil {
			return providers, fmt.Errorf("invalid configuration for provider %q: %w", id, err)
		}
		if err := providers.Register(id, provider); err != nil {
			return providers, err
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || decoder.Decode(new(json.RawMessage)) != io.EOF {
		return providers, fmt.Errorf("provider configuration must contain one JSON object")
	}
	if _, found := providers.Get(imposter.ID); !found {
		return providers, fmt.Errorf("missing configuration for provider %q", imposter.ID)
	}
	return providers, nil
}
