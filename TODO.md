# TODO

## Kubernetes deployment and autoscaling

- [ ] Plan a Kubernetes Deployment and Service for the gateway. Define readiness checks and how to drain in-flight requests during rolling updates and scale-down.
- [ ] Decide which metrics should drive the Horizontal Pod Autoscaler (HPA). Set replica bounds with the database and bank provider capacity in mind.
- [ ] Fix deduplication across pods before enabling multiple replicas. Today, each process keeps its own request keys and payment records, and a payment lookup returns `404` while the bank decision is pending. A merchant can see `404` and retry with the same key on another pod while the first pod is still processing the payment. The second pod can then start a duplicate authorization.
- [ ] Use a shared database to claim `(merchant_id, request_key)` and create the pending payment in one transaction before contacting the bank. Only the pod that wins the claim starts the authorization. Retries return the original payment ID, and status lookups distinguish pending or unresolved payments from unknown IDs.
- [ ] Decide how to reconcile payments if a pod exits or the bank response is lost. Keep the original request key and bank reference, look up the existing authorization, and guard status updates so a stale write cannot overwrite a confirmed decision.
- [ ] Verify that concurrent submissions with the same key on different pods return the same payment ID without starting a second authorization. Repeat with a merchant retry during pod termination.

## Environment-specific configuration and live reload

- [ ] Define separate settings for local, staging, and production. Use ConfigMaps for non-sensitive configuration files and Secrets for credentials, with a documented way to supply both in each environment.
- [ ] Extend the startup-only `-provider-config` loader to reload supported settings from mounted files while the gateway is running. Decide which settings and credentials can be updated this way.
- [ ] Validate each update before applying it, swap the active configuration atomically, and keep the last valid version if a reload fails. Keep in-flight payments on the provider configuration they started with.
- [ ] Verify that every replica applies a valid configuration change without a redeployment, and that an invalid update leaves the previous configuration active.
