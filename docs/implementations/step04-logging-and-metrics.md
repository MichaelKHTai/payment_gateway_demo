# Step 4 — Logging and metrics

The gateway instruments `POST /api/payments` and `GET /api/payments/{id}`. Metrics count requests and outcomes and support alerting. Error logs provide context for investigating alerts. The VictoriaMetrics Go SDK holds the counters in process and exposes them at `GET /metrics` in Prometheus format for a collector to scrape.

## Error logs

Write `ERROR` records as JSON to stdout with `log/slog`. Log startup and server failures, and emit one error log when a payment request ends in a gateway or bank failure. Count all payment outcomes in metrics, including merchant errors, cancellations, and confirmed declines.

For payment errors, use the same `route`, `source`, and `reason` values as the outcome counter so operators can find matching logs in the alert’s time window. Include a safe, gateway-owned error message and a server-generated `request_id`. Return that ID in `X-Request-ID` on the error response so a merchant can identify the exact request when reporting a failure. Include `payment_id` when assigned and, for a bank failure, the provider and upstream HTTP status when available.

Use an allowlist of log fields. Keep card numbers, last four digits, expiry dates, CVVs, credentials, headers, raw URLs, query strings, and request and response bodies out of telemetry. Bank diagnostic bodies remain governed by the existing internal retention rules. [Provider data handling](step03-provider-modularization.md#gateway-errors)

## Counters

The gateway creates one counter set at startup. Request totals start at zero and each outcome series appears as soon as the gateway records it. The fixed `route` label values are `POST /api/payments` and `GET /api/payments/{id}`. Run `curl http://localhost:8090/metrics` to inspect the current counters. The counters reset when the gateway restarts.

| Counter | Labels | Increment |
| --- | --- | --- |
| `payment_gateway_requests_total` | `route` | Once at entry to either payment handler, before decoding or validation. |
| `payment_gateway_request_outcomes_total` | `route`, `outcome`, `source`, `reason` | Once when the handler finishes, using its final result. |

For a failure count, select `outcome="failed"`. Group it by `source` to distinguish `gateway` from `bank`, or by `reason` to count specific failures. Keep label values to the fixed sets below. Request IDs, payment IDs, free-text messages, and raw input values belong outside metric labels.

| Outcome | Source | Reason |
| --- | --- | --- |
| `authorized`, `declined`, `retrieved` | `none` | `none` |
| `failed` | `merchant` | `invalid_json`, `request_too_large`, `invalid_card_number`, `invalid_expiry_month`, `missing_expiry_year`, `card_expired`, `invalid_currency`, `unsupported_currency`, `invalid_amount`, `invalid_cvv`, `payment_not_found` |
| `failed` | `gateway` | `provider_not_registered`, `payment_id_generation_failed`, `bank_request_preparation_failed`, `unexpected_error` |
| `failed` | `bank` | `timeout`, `rate_limited`, `authentication_failed`, `bad_gateway`, `unavailable`, `transport_error`, `invalid_response`, `unexpected_status` |
| `cancelled` | `none` | `request_cancelled`, `request_deadline_exceeded` |

A confirmed decline counts as a bank decision with its own outcome. A bank `401` or `403` counts as `bank/authentication_failed` because it was returned by the upstream call. A gateway error building the outbound request counts as `gateway/bank_request_preparation_failed`. When a request ends without a decision because its context was cancelled or its deadline expired, record `cancelled`. A provider client timeout while the request context is still active counts as `bank/timeout` if it ends the submission.

A retried authorization or a status lookup stays within the original merchant request. Two failed attempts followed by an authorization produce one request and one `authorized` outcome. If a lookup fails, returns `pending`, or returns `not_found` after the last allowed authorization attempt, the triggering authorization failure supplies the terminal reason and message.

## Implementation order

1. Wire the logger and a small counter interface at startup. The VictoriaMetrics SDK implements the counter updates, and handler tests inject an in-memory recorder. Keep SDK calls outside the provider adapters.
2. Record the request at handler entry and increment the outcome counter when the handler finishes. For a terminal gateway or bank failure, generate a request ID before writing the response and use it in both the response header and the error log. Keep stable validation codes alongside existing merchant-facing messages.
3. Use the existing provider error codes and recovery actions. Add a safe reason for cases that share `ProviderBadGateway`, so a bank `502`, a transport failure, a malformed or oversized `200` response, and an unexpected bank status can be counted separately. Set the reason in the adapter where the failure is classified and carry it through `submitPayment`. Keep the existing merchant responses and retry policy. [Provider adapter](../../internal/bank/imposter/client.go) [Gateway retry loop](../../internal/handlers/bank_payment.go)

## Acceptance checks

- Verify that successful POSTs, including confirmed declines and zero-amount verifications, and successful GETs each increment one request counter and one outcome counter with zero log records.
- Verify that an invalid request, an unsupported currency, and an unknown payment each produce the corresponding merchant failure with zero bank calls and zero log records. Check that malformed JSON and an oversized request have distinct reasons.
- Verify that an unregistered provider and an outbound request preparation error count as gateway failures. Verify that a bank authentication error, a terminal timeout, and a malformed bank response count as distinct bank failures. Check that each emits one `ERROR` record whose `route`, `source`, and `reason` match the counter labels and whose `request_id` matches the response’s `X-Request-ID`. Send two requests that fail for the same reason and check that their request IDs differ. Check that bank errors include the provider and the upstream HTTP status when the bank responds.
- Exercise a retry that recovers, retries that exhaust the budget, a failed lookup, and request cancellation during a retry wait. For each case, verify one request and one terminal outcome. Verify one error log for each terminal bank failure and zero logs for recovery and cancellation. Check that cancellation is distinguishable from a provider timeout in the outcome counter.
- Verify that startup and server failures emit `ERROR` records and that routine lifecycle events, `/ping`, and Swagger emit zero log records.
- Capture the JSON logs and inspect the metric labels. Supply test card data, dummy credentials, a query string, and a bank diagnostic body, and verify that none of those values appear. Check log levels, safe error messages, and that metrics use route templates for lookups with different IDs.
- Run `go test ./...` and `go test -race ./...`.
