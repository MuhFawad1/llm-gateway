# ADR 0002: The gateway owns retries, fallback and circuit breaking

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

Provider SDKs retry on their own. Stacking SDK retries under gateway retries multiplies
latency during an outage, and an SDK has no way to move a request to another cloud.

## Decision

- SDK retries are disabled (`option.WithMaxRetries(0)`); one policy lives in the router.
- Each alias lists ordered targets. A retryable failure (408, 409, 425, 429, 5xx, network
  timeout) is retried with jittered exponential backoff, then the next target is tried.
- Non-retryable failures (400, 404, 422) return immediately: the same request would fail
  on every target. Upstream 401/403 become 502, because they mean the gateway's own
  credentials are wrong, not the client's.
- A circuit breaker per upstream opens after consecutive failures and admits one trial
  request after a cooldown, so a dead provider stops costing every request its timeout.
- Streams can fall back only until the first byte reaches the client. After that, an
  error is sent as an in-stream event, because the status line is already 200.

## Consequences

- Provider outages turn into slightly slower responses instead of errors, and the
  fallback rate per target pair is a first-class metric.
- Retryable classification is the contract to protect: a misclassified 400 would cause
  pointless fallbacks. Tests pin it for both provider types.
