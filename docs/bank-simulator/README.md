# Bank simulator responses

The existing simulator exposes `POST /payments`. Step 2 assumes it accepts the gateway payment UUID in the `reference_id` JSON field. Retries and provider status lookups use that same UUID. The provider status lookup is a gateway stub that always returns `NotFound`. See the [simulator configuration](../../imposters/bank_simulator.ejs) and the [Step 2 specification](../implementations/step02-reference-id-and-bank-error-mapping.md).

## Current responses

| Status | When it occurs |
| --- | --- |
| `200 OK`, `authorized: true` | The card number ends in an odd digit. |
| `200 OK`, `authorized: false` | The card number ends in `2`, `4`, `6`, or `8`. This is a bank decline. |
| `400 Bad Request` | A required field is missing, or the request does not match a simulator stub. |
| `503 Service Unavailable` | The card number ends in `0`. |

## Additional provider error cases

These responses are part of the Step 2 design. Use a test HTTP server when a response has no simulator fixture.

| Status | Meaning for the gateway |
| --- | --- |
| `408 Request Timeout` | The bank responds with a request timeout. Retry with backoff. |
| `429 Too Many Requests` | The bank rate-limits the request. Retry with backoff. |
| `502 Bad Gateway` | An upstream failure may leave the payment outcome unknown. Look up the reference before retrying. |
| `503 Service Unavailable` | The service is temporarily unavailable and the outcome may be unknown. Look up the reference before retrying. The simulator already provides this response. |
| `504 Gateway Timeout` | An upstream timeout may leave the payment outcome unknown. Look up the reference before retrying. |
| Other HTTP errors, including `400`, `404`, and `500` | Return the bank HTTP status immediately with `Declined`. |

Test bank client timeouts with a server that delays its response. The gateway treats a client timeout as `408` while the incoming request remains active. Other transport failures and invalid bank responses return `502` with `Declined` and end the submission immediately. See the [gateway response mapping](../implementations/step02-reference-id-and-bank-error-mapping.md#bank-response-handling).
