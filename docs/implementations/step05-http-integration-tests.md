# Step 5 — HTTP integration tests

Build and start the payment gateway as a subprocess. Use an HTTP client to send `POST /api/payments` and `GET /api/payments/{id}` requests to the running app. The suite exercises the production entry point, provider configuration, HTTP routing, request validation, bank adapter, and in-memory storage together.

## Test setup

1. Put the suite in `integration/` behind the `integration` Go build tag. Run `go build` from the repository root once per suite and write the gateway binary to a temporary directory. Start the binary with a temporary `-provider-config` file that points `imposter_bank` at a local `httptest.Server` serving `POST /payments`. The fixture scripts bank responses and records requests so the tests can verify what the gateway sent.
2. Add a `-listen-address` flag with the existing default of `:8090`. In tests, pass `127.0.0.1:0` and have the gateway print the bound address on its own stderr line after opening the listener. Enable address reporting for port-zero runs and keep stdout available for JSON logs. Letting the gateway bind the listener gives each run its own port.
3. Wait for `GET /ping` to return `200 OK` and `{"message":"pong"}` before sending payments. Bound startup and HTTP requests with deadlines. Capture stdout and stderr and include them on failure. Register subprocess cleanup immediately after launch. Send a shutdown signal, wait for exit, and kill and reap the child if it exceeds the shutdown deadline.
4. Use synthetic card data, a future expiry relative to the current UTC year, and separate request keys for independent submissions. Reset the fixture's responses and call records between cases, or give the case its own fixture and gateway. Gate the in-flight duplicate case on channels so the test controls when the bank responds.

## Use cases

For payment responses, compare decoded JSON fields and check `Content-Type`. A confirmed payment or verification includes a gateway UUID, the decision and type, the four-character card suffix, the submitted expiry, normalized currency, and the integer amount in minor units. Check that merchant responses omit the full card number, CVV, provider diagnostics, and bank authorization fields.

| Use case | Expected result |
| --- | --- |
| Authorize and retrieve a payment | Bank returns `200` with `authorized: true`. POST returns `201`, `Authorized`, and `type: payment`. Submit lowercase `gbp` and check that both the response and the bank request use `GBP`. Check that the bank receives the gateway UUID as `reference_id`, expiry as `MM/YYYY`, and the original amount. GET by UUID returns `200` with the same JSON and adds zero bank calls. |
| Decline and retrieve a payment | Bank returns `200` with `authorized: false`. POST returns `201` with `Declined`. GET returns `200` with the same decline details. Use a card suffix with leading zeroes and check that all four digits survive the round trip. |
| Verify a card with amount zero | POST returns `201` with `type: verification` and `amount: 0`. The bank receives `amount: 0` and GET returns `200` with the same verification details. |
| Reject an unreadable request | Malformed JSON, trailing JSON, and a body over 64 KiB each return `400` with `Rejected` and `Expected one JSON payment request`. The bank receives zero calls. |
| Reject invalid payment fields | Missing or blank `merchant_id` or `request_key`, invalid card number or CVV, missing expiry year, invalid expiry month, expired card, invalid currency format, and missing, negative, or fractional amounts return `400` with `Rejected` and the expected validation message. The bank receives zero calls. Correct a rejected request using the same merchant and key and verify that it can return `201`. |
| Reject an unsupported currency | A valid three-letter code such as `JPY` returns `400` with `Rejected` and `currency must be GBP, USD, or EUR`. The bank receives zero calls. |
| Retrieve an unknown ID | GET with an unused UUID returns `404` and `{"message":"Payment not found"}`. The bank receives zero calls. |
| Replay a confirmed request | The same `merchant_id` and `request_key` return `409` with the original `id` and `Duplicate payment request`. The bank receives one authorization in total. Reuse the key under a different merchant and check that POST returns `201` with a new ID. |
| Replay while the authorization is pending | Hold the first bank call open. A second POST with the same merchant and key returns `409` with the in-flight ID. GET by that ID returns `404` while the bank is pending. Release the bank response and check that the first POST returns `201` and GET returns `200`. The bank receives one authorization in total. |
| Recover from bank rate limiting | The bank returns `429` once and authorizes the second attempt. POST returns `201` with `Authorized`. Both bank requests use the same `reference_id`, which matches the response ID. |
| Exhaust retries after bank unavailability | The bank returns `503` for all four authorization attempts, using the same reference throughout. The gateway returns `503` and `{"message":"The bank is temporarily unavailable"}`. A replay returns `409` with that reference, GET by the same ID returns `404`, and the replay and lookup add zero bank calls. |
| Handle a terminal bank error | A bank `401` returns gateway `503` with `The gateway could not authenticate with the bank`. A bank `200` with no valid boolean `authorized` returns gateway `503` with `Could not obtain a bank decision`. Each case makes one bank call and returns a nonempty `X-Request-ID`. |
| Verify operation metrics and logs | Scrape `GET /metrics` and compare counter deltas for authorization, retrieval, retry recovery, and terminal bank failure. Each merchant request records one request and one outcome despite retries. For a terminal bank failure, match the response's `X-Request-ID` to one JSON `ERROR` log and check the route, provider, reason, and upstream status. |
| Reject invalid startup configuration | Start the binary with a missing file or an invalid provider endpoint. Verify that it exits with code `1` and emits a JSON startup error. |

Keep exhaustive validation permutations, retry timing, provider timeout, and lookup outcomes in the existing Go tests. The Imposter Bank status lookup currently returns `NotFound` inside the adapter. The subprocess suite can verify the resulting authorization attempts through the bank fixture.

## Make targets

The root `Makefile` provides these targets. `make test` runs the existing Go suite and the subprocess suite. Use `make test-integration` to run just the subprocess suite. Both suites run with the Go test result cache disabled.

```makefile
.PHONY: test test-unit test-integration

test: test-unit test-integration

test-unit:
	go test -count=1 ./...

test-integration:
	go test -count=1 -tags=integration ./integration
```

The integration suite starts its own gateway and bank fixture on ephemeral loopback ports. It can run alongside a local gateway and simulator, and the bank fixture only requires Go.

## Acceptance checks

- Run `make test` from the repository root and verify that both suites execute and pass.
- Run `make test-integration` twice and verify that each invocation starts a fresh gateway and passes while ports `8090` and `8080` are occupied.
- Force an HTTP assertion failure and verify that Make reports failure, the gateway output is available, and the gateway process exits.
