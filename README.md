# Instructions for candidates

This is the Go version of the Payment Gateway challenge. If you haven't already read the [README.md](https://github.com/cko-recruitment/) in the root of this organisation, please do so now. 

## Template structure
```
main.go - a skeleton Payment Gateway API
imposters/ - contains the bank simulator configuration. Don't change this
docs/docs.go - Generated file by Swaggo
.editorconfig - don't change this. It ensures a consistent set of rules for submissions when reformatting code
docker-compose.yml - configures the bank simulator
.goreleaser.yml - Goreleaser configuration
```

Feel free to change the structure of the solution, use a different test library etc.

### Running the gateway

Run `go run .` from the repository root to load the local Imposter Bank configuration. Start the simulator with `make bank-simulator`. The gateway listens on port `8090`. [Local provider configuration](testdata/providers.json)

Pass `-provider-config /path/to/providers.json` to load another file, including a Secret mounted by Kubernetes. The gateway reads the provider endpoints and credentials at startup. [Provider configuration](docs/implementations/step03-provider-modularization.md#provider-configuration)

### Swagger
This template uses Swaggo to autodocument the API and create a Swagger spec. The Swagger UI is available at http://localhost:8090/swagger/index.html.
