# Step 3 — Payment provider modularization

Give each payment provider its own Go adapter. Ship one adapter under the ID `imposter_bank`, backed by the existing simulator. The gateway selects the provider using information from the existing payment request. In Step 3, the selector is a stub that always returns `imposter_bank`. Merchants continue to use the existing HTTP request schema.

## Responsibilities

| Component | Responsibility |
| --- | --- |
| Gateway | Validate and normalize the merchant request, select a provider and resolve it through the registry, create the payment UUID, run the submission, and serve POST and GET responses. Own the retry loop, request cancellation, and repository writes. |
| Provider adapter | Declare supported currencies, own the authorization and lookup endpoints and authentication, encode outbound requests, parse responses, and classify failures into gateway actions. Supply a bounded retry policy appropriate to the provider. |

## Provider selection and currency validation

1. The gateway validates the existing `POST /api/payments` request fields, checks that `currency` is three ASCII letters, and normalizes it to uppercase.
2. The gateway calls `selectProvider(cardNumber)` with the validated card number for both payments and zero-amount verifications. The stub ignores its input and returns `imposter_bank`. The selector takes no CVV and makes no external lookup. The gateway resolves the returned ID through the registry. If the selector returns an unregistered ID, return `500` with `Rejected` before any provider call or repository write.
3. Check the normalized currency against the selected adapter’s capabilities. An unsupported currency returns `400` with `Rejected` before any provider call or repository write. The Imposter Bank message remains `currency must be GBP, USD, or EUR`. The gateway forwards the normalized currency and the original integer amount in minor units, including zero.
4. Once validation passes, the gateway generates one UUID and saves the initial submission with its resolved provider ID. Every authorization attempt and lookup uses that adapter and UUID. `GET /api/payments/{id}` reads the confirmed payment from the repository without calling a provider. The provider ID stays in the internal submission record.

Changing providers means the gateway selector returns another registered ID for a new submission. A failed or unresolved submission stays with the provider that received it, since an authorization may already have taken effect there.

## Go design

Use `internal/bank` for the shared provider contract and a registry keyed by provider ID. Put the concrete simulator adapter in `internal/bank/imposter`. Wire the selector and registry in `internal/api` at startup with the `imposter_bank` entry and its configured authorization URL. Reject duplicate registrations or a missing `imposter_bank` entry in the Step 3 startup wiring. The handler receives the selector and registry. Tests can register adapters under distinct IDs and supply a selector that returns a test provider ID.

| Contract | What crosses the boundary |
| --- | --- |
| Provider capabilities | Supported currency codes, a finite maximum number of authorization attempts, and the delay policy for retries. |
| `Authorize(ctx, payment)` | One attempt using a provider-neutral input with the gateway reference, card number, separate expiry month and year, currency, amount, and CVV. Return a confirmed `Authorized` or `Declined` decision, or a classified failure. |
| Authorization failure | A gateway-owned error and a recovery action of `Stop`, `Retry`, or `Lookup`. Include the upstream HTTP status and a screened diagnostic body for internal use when available. |
| `LookupPayment(ctx, reference)` | A normalized `Authorized`, `Declined`, `NotFound`, or `Pending` result, or an error. An adapter without a usable lookup uses `Stop` for ambiguous failures unless its authorization contract makes retry safe. |

Keep vendor DTOs, wire field names, authentication, and raw response interpretation in the adapter. The gateway uses normalized input to build merchant payment details. It executes the adapter’s recovery action without branching on upstream HTTP statuses. For `Retry`, the gateway passes the classified failure and the overall retry number to the adapter’s delay policy and waits if attempts remain. `Lookup` runs even after the last allowed authorization attempt. A confirmed lookup completes the payment. `NotFound` permits an immediate retry if attempts remain, and a pending or failed lookup ends the submission with the gateway error from the triggering authorization attempt. Both retry paths use one attempt budget. The incoming context governs calls and waits.

## Gateway errors

The gateway defines its own errors and maps them to the merchant HTTP status, `payment_status`, and message. Each provider adapter maps its upstream failures to those gateway errors. For example, a provider’s rate-limit response maps to the gateway’s rate-limit error, which returns `429` with `Declined`. The adapter also classifies the recovery action, so providers can follow different retry or lookup rules for the same upstream status.

Preserve Imposter Bank’s Step 2 behavior through its mapping, including the existing immediate `4xx` and `5xx` responses. For those status-preserving cases, the gateway’s provider error accepts a validated upstream `4xx` or `5xx` status and supplies its own `Declined` response and message. Request preparation failures use the gateway’s `500` error with `Rejected`.

Keep full card numbers, CVV, and provider credentials out of logs, merchant responses, and submission records. Keep the existing response size limit and card-data screening for Imposter Bank diagnostics. Future adapters should account for their own request field aliases and response formats before retaining upstream bodies.

## Provider configuration

At startup, read a JSON file with connection settings keyed by provider ID. Kubernetes will mount the file from a Secret. Pass its path to the application with `-provider-config`. The gateway validates the file and injects each adapter’s `endpoint` and any required `credentials` when building the registry. Startup errors identify the missing or invalid setting without printing file contents or credential values.

For local runs, `go run .` loads `testdata/providers.json` and routes to the simulator at `http://localhost:8080/payments`. Automated tests write mock files with the same structure and point them at their HTTP test servers. Imposter Bank requires no credentials. Mock files use dummy values for adapters that need authentication. [Local provider configuration](../../testdata/providers.json)

## Imposter Bank compatibility

| Concern | `imposter_bank` behavior |
| --- | --- |
| Connection | `POST http://localhost:8080/payments`, no authentication, five-second client timeout per call, and no redirects. |
| Request | JSON fields `reference_id`, `card_number`, `expiry_date` formatted as `MM/YYYY`, `currency`, `amount`, and `cvv`. Send the gateway UUID as `reference_id`. |
| Successful response | Require `200 OK` and a valid boolean `authorized`. Map `true` and `false` to confirmed `Authorized` and `Declined`, respectively. |
| Currencies | `GBP`, `USD`, and `EUR`. A different adapter can declare `JPY` without a gateway-wide currency list. |
| Retry | `408`, `429`, and a client timeout while the incoming request is still active use delayed retry. A client timeout maps to `408`. Keep the four-POST budget and the `2s`, `4s`, `8s` delays indexed by the overall retry number. |
| Lookup | `502`, `503`, and `504` trigger a lookup by the gateway UUID, including on the last attempt. Keep the Step 2 lookup stub that returns `NotFound` without an HTTP call. |
| Terminal failures | Other `4xx` and `5xx` end immediately with the upstream status. Unexpected responses and other transport failures end with `502`. Terminal provider failures return `Declined` with a gateway-owned message. Request preparation errors return `500` with `Rejected`. |

Keep confirmed decisions retrievable with the existing response fields, including four-character card suffixes and `type: verification` for zero amounts. Failed submissions stay internal. See the [Step 1 payment flow](step01-payment-processing-and-retrieval.md) and [Step 2 error handling](step02-reference-id-and-bank-error-mapping.md).

## Implementation order

1. Extract the provider-neutral authorization input, capabilities, and outcomes. Move the existing HTTP client, simulator wire structs, response parsing, diagnostics screening, lookup stub, and Step 2 error mapping into the Imposter Bank adapter.
2. Add the startup configuration loader and wire the gateway selector stub and registry through `internal/api` and the payment handler. Validate provider currencies after routing. Record the chosen provider on the internal submission and drive the existing retry loop and merchant error responses from adapter outcomes.
3. Update the Swagger annotations and generated contract to describe provider-dependent currencies. Remove the fixed response currency enum so other registered adapters can return their supported currencies.
4. Run the existing payment and retry checks. Add a test-only second adapter with a distinct currency, endpoint, authentication, wire format, and failure mapping to verify the integration seam.

## Acceptance checks

- Existing merchant requests reach Imposter Bank for different valid card numbers. An invalid request makes zero provider calls and creates zero records. A test selector returning an unregistered ID produces `500` with `Rejected`, zero provider calls, and zero records.
- With a test selector that chooses the second adapter, a merchant request with lowercase `jpy` reaches it as `JPY`. The adapter uses its own request and response formats and authentication. It maps an upstream `503` to a gateway `502` with `Declined` and stops after one attempt, while Imposter Bank triggers a lookup. A request for `JPY` routed to Imposter Bank returns `400` with `Rejected`, zero provider calls, and zero records.
- Load both adapters from a mock Secret file. Verify that missing or invalid settings produce a startup error and that dummy credentials stay out of diagnostics.
- Every retry and lookup uses the original provider and UUID. Verify the Step 2 mixed sequence `429 → 503 → 429`, the final-attempt lookup, a confirmed lookup result, and cancellation during a retry wait. A provider failure never triggers authorization through a second provider.
- Confirmed payments and zero-amount verifications still return `201` and can be retrieved with `200`. Failed submissions remain internally inspectable and return `404` through GET. Verify that merchant responses and stored records exclude raw card credentials and that provider diagnostics follow the existing retention rules.
- Run `go test ./...` and `go test -race ./...`.
