# ADR 0003: In-memory limits per replica now; a shared store for exact multi-replica limits

- **Status:** Accepted (revisit when running more than two replicas)
- **Date:** 2026-11-29

## Context

Teams have requests-per-minute limits, daily token budgets and monthly spend budgets.
Exact enforcement across replicas needs shared state. That adds a dependency (Redis or
similar) to every request and a failure mode (what happens when the store is down).

## Decision

- Version one keeps counters in memory: a token bucket per team for request rate, and
  per-day and per-month counters for tokens and spend, reset on UTC boundaries.
- Budgets are checked before a call (with a cheap prompt-size estimate) and charged with
  exact provider usage afterwards.
- With N replicas the effective limits are up to N times the configured values. The Helm
  chart defaults to 2 replicas and the README states this plainly.

## Consequences

- No extra infrastructure, and nothing in the request path that can fail besides the
  upstream itself.
- The `limits.Limiter` is the seam for a shared store: Redis `INCRBY` with expiry for the
  budgets and a sliding window or GCRA for the request rate. When the store is down,
  the gateway should fail open for rate and fail closed for spend, a choice to make with
  finance rather than in code review.
