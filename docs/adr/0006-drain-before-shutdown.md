# ADR 0006: Keep serving for a few seconds after termination starts

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

On SIGTERM the gateway closes its listeners and drains in-flight requests for up to
30 seconds. Kubernetes sends SIGTERM at the same moment that it starts removing the pod
from Service endpoints. Until every node's proxy rules catch up, new connections are
still sent to the terminating pod, and it refuses them.

Under synthetic traffic in gitops-argocd-fleet, every promotion of a canary showed this.
When the old pods were removed, about six connections failed within a minute, which
amounts to a short error spike on every deploy.

## Decision

- The chart adds a `preStop` hook that sleeps for `shutdownDelaySeconds` (default 5)
  before Kubernetes sends SIGTERM. It uses the native `sleep` action, because the image
  is distroless and has no shell.
- `terminationGracePeriodSeconds` is that delay plus 40 seconds: the gateway's 30-second
  drain, plus margin.
- No code change: the gateway's shutdown is already graceful once the delay has passed.

## Consequences

- Pods are removed from endpoints while they are still serving, and they stop accepting
  connections only after the proxies have stopped sending them any.
- Each termination takes five seconds longer, so rollouts and scale-downs take slightly
  longer.
- The native sleep action needs Kubernetes 1.30 or later. Every supported EKS, AKS and
  GKE version meets that. Set `shutdownDelaySeconds: 0` on older clusters.
