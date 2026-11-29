# ADR 0005: One immutable ConfigMap per configuration

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

Up to 0.1.0 the chart rendered the gateway config into one ConfigMap with a fixed name,
and put a checksum of it on the pod template so that a config change rolled the pods.
That rolls the pods, but every ReplicaSet still mounts the same object.

A canary test in [gitops-argocd-fleet](https://github.com/MuhFawad1/gitops-argocd-fleet)
showed what that costs. A release whose only change was a broken config was correctly
aborted by Argo Rollouts. The abort scaled the stable ReplicaSet back up, and its new
pods read the shared ConfigMap, which by then held the broken config. They served 503s
while the old stable pods, started earlier, still served 200s. The rollback restored
the pod template but not the config it depends on.

## Decision

- The ConfigMap is named `<release>-<first 10 hex characters of sha256(config)>` and
  is `immutable: true`. The Deployment mounts it by that name, so the config is part of
  the pod template and each ReplicaSet is bound to its own config.
- Older ConfigMaps are kept, because older ReplicaSets (stable pods during a canary,
  or the target of a rollback) still need them:
  `helm.sh/resource-policy: keep` for Helm, and `Prune=false` with `IgnoreExtraneous`
  for Argo CD, so that a kept ConfigMap does not mark the application out of sync.
- The checksum annotation is gone; the name change already rolls the pods.

## Consequences

- A rollback, a canary abort or a `kubectl rollout undo` gets the config that was
  running before, exactly.
- One ConfigMap is left behind per config change. They are small (a few KB), but they
  need a cleanup: delete those that no ReplicaSet of the release references.
  That job is on the roadmap.
- Upgrading from 0.1.0 is the exception. The old fixed-name ConfigMap carries none of
  these annotations, so the upgrade sync prunes it. Until the new pods are stable, an
  abort of that one upgrade cannot start new 0.1.0 pods.
- CI renders the chart twice with different configs and checks that the names differ,
  that the Deployment mounts the rendered name and that the ConfigMap is immutable.
