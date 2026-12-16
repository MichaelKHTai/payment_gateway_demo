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

### Running tests

Run `make test` for the existing Go tests and the HTTP integration suite. Run `make test-integration` for the HTTP suite alone. It starts the gateway and a bank fixture on local ephemeral ports. [Step 5 integration tests](docs/implementations/step05-http-integration-tests.md)

### Retrying payment requests

Send `merchant_id` and `request_key` in the `POST /api/payments` body. Use a new key for each intended payment and reuse the same key on retries. The gateway returns `409 Conflict` and the original payment `id` if it has already accepted that pair. Use `GET /api/payments/{id}` to retrieve the confirmed bank decision. A pending or unresolved decision returns `404`.

The challenge stores request keys in memory for the life of the process. In production, use a separate `payment_requests` table in the shared database. Set `(merchant_id, request_key)` as the composite primary key with case-sensitive comparison and `payment_id` as a foreign key to the existing payment record. Verify the submitted merchant ID against the authenticated merchant. Insert the initial payment record and claim the unique request key in one transaction, then commit before contacting the bank. On a key conflict, roll back the proposed payment row and read the original payment ID. Keep the mapping if the bank outcome is unknown so a merchant retry cannot start another authorization.

### Swagger
This template uses Swaggo to autodocument the API and create a Swagger spec. The Swagger UI is available at http://localhost:8090/swagger/index.html.
