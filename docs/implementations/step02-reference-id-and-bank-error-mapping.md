# Step 2 — Payment IDs and bank error mapping

The gateway uses the payment ID as the bank reference, classifies bank errors, and applies a bounded retry policy. This step builds on the [Step 1 payment flow](step01-payment-processing-and-retrieval.md). See the [bank simulator README](../bank-simulator/README.md) for current and assumed provider responses.

## Payment ID and bank reference

After gateway validation, generate one version 4 UUID as the payment ID. Merchant responses use `id`, and the bank request calls the same value `reference_id`. Reuse that ID for all bank POSTs, retries, and provider status lookups for the submission.

Save the submission under its payment ID before the first bank POST. Keep bank error bodies as received when they pass the card-data check and fit within the 64 KiB response limit. For an omitted body, retain the bank HTTP status. Merchant responses omit bank error bodies. Confirmed payments are retrievable through `GET /api/payments/{id}`. Failed submissions are available only in the internal repository.

Assume the simulator accepts the extra JSON field. Implement the provider status lookup as a gateway stub that takes `reference_id` and returns `NotFound` without making an HTTP call.

## Bank response handling

Use structured bank errors so the gateway can classify each result by HTTP status or transport failure. One submission can make the initial POST and up to three additional POSTs. Both retry paths draw from that budget. For a timeout or rate-limit retry, wait 2 seconds before retry 1, 4 before retry 2, and 8 before retry 3. For example, `429 → 503 → 429` triggers a two-second wait, an immediate retry after a `NotFound` lookup, and an eight-second wait. Use fixed delays for `429` and assume the bank supplies no `Retry-After` header.

| Bank POST result | Gateway action |
| --- | --- |
| `200 OK` with a valid `authorized` value | Complete using the bank decision. |
| `408 Request Timeout`, `429 Too Many Requests`, or a bank client timeout while the incoming request is active | Retry with the fixed delay if budget remains. |
| `502 Bad Gateway`, `503 Service Unavailable`, or `504 Gateway Timeout` | Look up the provider status by `reference_id` on every such result, including the last allowed POST. |
| Other bank HTTP errors, including `401` and `403`, transport failures, or unexpected bank responses | End the submission. |

When a bank failure ends the submission, the gateway returns `503 Service Unavailable` with a message describing the reason. A confirmed bank decision returns `201` with payment details and `payment_status` set to `Authorized` or `Declined`. Invalid merchant requests return `400` with `payment_status: "Rejected"` and a validation message before creating a record. Internal failures preparing the bank request return `500` with a message.

## Provider status lookup

If the lookup finds a confirmed decision, complete the submission with that decision and save the payment. If it returns `NotFound` and budget remains, retry the original POST immediately. If the lookup returns `NotFound` after the last POST, returns a pending status, or fails, end the submission with the triggering POST error. `NotFound` here is the result of the provider lookup. An HTTP `404` from the bank POST follows the immediate error rule.

Keep the five-second bank client timeout per call. Use the incoming request context for bank calls, status lookups, and retry waits so a cancelled request stops further work. The incoming context also governs any deadline for the whole submission.

## Acceptance checks

- Check that invalid merchant requests make zero bank calls and create zero records. Check that each valid submission gets its own payment UUID and every bank POST and lookup uses that UUID as `reference_id`. Check that merchant payment details use `id` and that merchant responses exclude the bank error body. Verify that eligible bank error bodies are retained internally and that a body containing card data leaves only the bank HTTP status.
- Use a test HTTP server for `408`, `429`, `502`, and `504`. Cover `503` with the existing simulator case or a test server. Check the `2s`, `4s`, and `8s` waits and four-POST limit. Verify that sustained timeouts and rate limits return `503` with only a message. Exercise `429 → 503 → 429` to verify both paths consume the same retry budget.
- Check that each `502`, `503`, or `504` triggers a lookup using the original UUID, including after the last POST. Verify that `NotFound` on the last lookup returns the gateway error for the final POST. Use a lookup test double to check that a confirmed decision produces one retrievable payment with a `201` response and that a pending lookup or lookup error stops further POSTs.
- Check that bank authentication failures, other HTTP errors, transport failures, and malformed success responses return `503` with only a message. Each case makes one POST and zero lookups.
- Check that a gateway error preparing the bank request returns `500` with only a message and makes zero bank calls.
- Check that cancellation interrupts a retry wait and prevents another POST. Verify that a valid bank decision after a retry creates one retrievable payment record and ends the retry loop.
