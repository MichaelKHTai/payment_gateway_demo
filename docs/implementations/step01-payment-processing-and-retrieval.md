# Payment processing and retrieval v1

A merchant can submit a card payment or a zero-amount verification and retrieve it by gateway payment ID after the acquiring bank authorizes or declines it. The gateway rejects invalid requests before calling the bank or creating a record. Use the supplied bank simulator and the existing in-memory repository. Payment records are available until the gateway process restarts.

## API contract

| Request | Result | Response |
| --- | --- | --- |
| `POST /api/payments` | The bank authorizes the payment | `201 Created` with payment details and `payment_status` set to `Authorized`. |
| `POST /api/payments` | The bank declines the payment | `201 Created` with payment details and `payment_status` set to `Declined`. The decline has a payment ID and can be retrieved. |
| `POST /api/payments` | The gateway rejects the request during validation | `400 Bad Request` with `payment_status` set to `Rejected` and a validation message. The gateway makes zero bank calls and creates zero records. |
| `POST /api/payments` | The gateway cannot obtain a valid decision from the bank | A generic `502 Bad Gateway` error without a payment status or ID. The gateway creates no record. |
| `GET /api/payments/{id}` | The payment exists | `200 OK` with the same payment details returned by POST. |
| `GET /api/payments/{id}` | The payment ID is unknown | `404 Not Found`, as expected by the existing handler test. |

Payment details contain `id`, `payment_status`, `type`, `card_number_last_four`, `expiry_month`, `expiry_year`, `currency`, and `amount`. Set `type` to `verification` when `amount` is zero and `payment` when `amount` is positive. Return `card_number_last_four` as a four-character string so leading zeroes survive. Keep the full card number and CVV out of responses, storage, and logs.

## Request validation

Require all six fields. Reject malformed JSON, missing or null fields, incorrect field types, and request bodies larger than 64 KiB before calling the bank.

| Field | Rule |
| --- | --- |
| `card_number` | String of 14–19 ASCII digits. |
| `expiry_month` | Integer from 1 to 12. |
| `expiry_year` | Integer. Accept the current expiry month through its last day in UTC, and reject any month and year before the current UTC month. The bank can still apply its own expiry cutoff. |
| `currency` | Three-character string. Normalize to uppercase and accept `GBP`, `USD`, or `EUR`. Send and return the uppercase code. |
| `amount` | Non-negative integer in minor units. Track whether the field was supplied separately from its numeric value so zero is accepted. |
| `cvv` | String of 3–4 ASCII digits. |

## Implementation order

1. Replace `card_number_last_four` in the POST request model with `card_number`. Validate the decoded request against the rules above. Use one payment details model, including `type`, for the POST and GET responses and for storage.
2. Use Go's HTTP client with a timeout and pass the incoming request context through. Send a POST to the simulator at `http://localhost:8080/payments` with `card_number`, `expiry_date` as `MM/YYYY`, `currency`, `amount`, and `cvv`. Map a valid `200 OK` response with `authorized: true` to `Authorized` and `authorized: false` to `Declined`.
3. Register `POST /api/payments` in the existing chi router. Validate the request before using the bank client. Use a gateway-generated ID for each confirmed bank decision and save the payment details before responding. Share one repository between POST and the existing `GET /api/payments/{id}` handler. Guard repository reads and writes with a mutex. Update GET to return `404` for unknown IDs.
4. Update the Swagger contract for POST and GET. Run the automated checks below and exercise both routes against the supplied simulator. Follow the Go template instructions for `imposters/` and `.editorconfig`. [Go template instructions](../../README.md#template-structure)

## Bank failures

Make a single bank attempt with a five-second timeout. A timeout, transport error, non-`200` response, malformed JSON, or missing or invalid `authorized` field results in the generic gateway error. A failure such as a `503` can leave the outcome unknown because the bank may have processed the request. Defer detailed error mapping, retries, and reconciliation to a later step.

## Acceptance checks

- Submit positive-amount requests using cards ending in an odd digit and a nonzero even digit. Check that each returns `201` with the expected status and `type` set to `payment`, and that GET returns the same details by ID.
- Submit a zero-amount request. Check that the gateway forwards `amount: 0` to the bank and returns the confirmed decision with `type` set to `verification` in POST and GET.
- Use a card whose last four digits start with zero. Check that POST and GET preserve all four characters and omit the full card number and CVV.
- Submit malformed JSON and requests with missing or invalid fields, including an omitted, null, negative, or fractional amount. Check that each returns `400` with `Rejected`, makes zero bank calls, and creates zero payment records.
- Check that the gateway accepts the current UTC expiry month and rejects the previous month. Check that lowercase and mixed-case supported currencies are normalized in the bank request and both gateway responses, and that unsupported currencies are rejected before calling the bank.
- Retrieve an unknown ID and check for `404`.
- Exercise the simulator's `503` branch with a card ending in zero. Use an HTTP test server to simulate a timeout, a bank-side error for a card expiring in the current month, and a malformed response or one missing a valid `authorized` value. Check that the gateway returns a generic `502`, makes one bank attempt, and creates no payment record.
- Run `go test ./...` and `go test -race ./...`.

References include the [assessment brief](../../INSTRUCTION_README.md#requirements), the [bank simulator](../../imposters/bank_simulator.ejs), and the [existing retrieval test](../../internal/handlers/payments_handler_test.go).
