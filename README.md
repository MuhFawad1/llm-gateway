# llm-gateway

[![CI](https://github.com/MuhFawad1/llm-gateway/actions/workflows/ci.yml/badge.svg)](https://github.com/MuhFawad1/llm-gateway/actions/workflows/ci.yml)
![Go](https://img.shields.io/badge/go-1.27-00ADD8)
![Upstreams](https://img.shields.io/badge/upstreams-Claude%20API%20%7C%20Bedrock%20%7C%20Vertex%20AI%20%7C%20Azure%20OpenAI%20%7C%20vLLM-informational)
[![Artifact Hub](https://img.shields.io/badge/Artifact%20Hub-llm--gateway-2D4857?labelColor=417598&logo=artifacthub&logoColor=white)](https://artifacthub.io/packages/helm/helm-charts1/llm-gateway)
[![License: MIT](https://img.shields.io/badge/license-MIT-green)](LICENSE)

An OpenAI-compatible gateway in front of Claude (on the Claude API, Amazon Bedrock and
Google Vertex AI), Azure OpenAI and self-hosted models. Every team gets one endpoint,
with:

- cross-cloud fallback
- per-team budgets and rate limits
- personal data redacted before prompts leave the network
- cost and reliability metrics

When teams call model providers directly, keys get scattered, spend has no ceiling, one
provider's outage takes applications down, and nobody can say which team sent card
numbers to which model. Putting a gateway on the path fixes all of that in one place,
without changing application code: any OpenAI SDK works by pointing `base_url` at it.

## What it does

| Capability | How |
|---|---|
| OpenAI-compatible API | `POST /v1/chat/completions` (streaming and not), `GET /v1/models` |
| Claude on three clouds | The Anthropic Go SDK's own clients for the Claude API, Bedrock and Vertex AI. Messages, system prompts, stop sequences and `reasoning_effort` are translated |
| Any OpenAI-compatible upstream | Azure OpenAI (`api-key`), Vertex AI's OpenAI endpoint (Google ADC), vLLM. Unknown request fields pass through unchanged |
| Fallback | Ordered targets per model alias, jittered retries for retryable errors only, and a circuit breaker per upstream. Streams fall back only before the first byte |
| Cost-aware routing | An `auto` alias sends short, tool-free prompts to a cheaper model |
| Teams | API keys stored as SHA-256 hashes; per-team model allow-list, requests per minute, daily token budget, monthly USD budget |
| Personal data | Per team: `redact` or `block` card numbers (Luhn-checked), SSNs, emails, phone numbers and AWS access keys, before anything leaves |
| Cache | Exact-match, partitioned by team, `temperature: 0` requests only |
| Observability | Prometheus metrics on a separate admin port; one JSON log line per request, never the prompt |

```mermaid
flowchart LR
    C[Apps and agents<br/>any OpenAI SDK] -->|Bearer team key| A
    subgraph G[llm-gateway]
        A[Auth and model<br/>allow-list] --> P[PII redact / block] --> L[Rate limits<br/>and budgets] --> R[Router<br/>aliases, auto route]
        R --> B{Breakers, retries,<br/>fallback}
    end
    B --> CA[Claude API]
    B --> BR[Claude on Bedrock]
    B --> VX[Claude on Vertex AI]
    B --> AZ[Azure OpenAI]
    B --> VL[vLLM]
    G -.-> M[(Prometheus<br/>:9090)]
```

## Quickstart (offline, no cloud credentials)

The demo config replaces every upstream with a mock. Its "Claude API" mock fails the
first two calls, so you can watch fallback happen.

```bash
go run ./cmd/llm-gateway -config configs/demo.yaml
```

```bash
for i in 1 2 3; do
  curl -s -D - -o /dev/null localhost:8080/v1/chat/completions \
    -H 'Authorization: Bearer sk-demo-payments' \
    -d '{"model":"claude-opus","messages":[{"role":"user","content":"Status of txn_1001? Email me at jane@example.com"}]}' \
    | grep -i x-llm-gateway-target
done
```

```text
X-Llm-Gateway-Target: claude-bedrock/anthropic.claude-opus-5-5   <- Claude API "down": served by Bedrock
X-Llm-Gateway-Target: claude-bedrock/anthropic.claude-opus-5-5
X-Llm-Gateway-Target: claude-api/claude-opus-5-5                 <- recovered
```

The upstream received `Email me at [REDACTED:EMAIL]`. The `research` team's policy is
`block`, so it gets a 400 instead:

```json
{"error":{"message":"request contains sensitive data: ssn","type":"invalid_request_error","code":"pii_detected"}}
```

And the metrics on `:9090/metrics` include:

```text
llm_gateway_fallbacks_total{from="claude-api/claude-opus-5-5",to="claude-bedrock/anthropic.claude-opus-5-5"} 2
llm_gateway_redactions_total{kind="email",team="payments"} 3
llm_gateway_cost_usd_total{model="anthropic.claude-opus-5-5",team="payments"} 0.000432
```

Or run the container: `docker build -t llm-gateway . && docker run -p 8080:8080 -p 9090:9090 llm-gateway`.

## Configuration

[`configs/production.example.yaml`](configs/production.example.yaml) shows the full
shape: Claude on the Claude API, Bedrock and Vertex AI behind one alias, Azure OpenAI,
a vLLM model, an `auto` route and three teams with different policies. Secrets are
never in the file: `${VAR}` placeholders and `*_env` fields read them from the
environment. Unknown keys and broken references fail at startup, all reported together.
Check a file with `llm-gateway -check -config <file>`.

| Section | Holds |
|---|---|
| `providers` | `anthropic` (`platform: api \| bedrock \| vertex`), `openai` (`base_url`, `auth`), `mock` |
| `models` | aliases with ordered `targets`, or a `route` (`simple`, `complex`, `max_simple_prompt_tokens`) |
| `teams` | `key_env` or `key_sha256`, `models`, `requests_per_minute`, `daily_token_budget`, `monthly_budget_usd`, `pii`, `max_request_bytes` (tightens `max_body_bytes` for the team; 413), `max_tokens` (rejects requests asking for more output tokens; 400) |
| `pricing` | USD per million tokens per upstream model, for cost metrics and budgets |
| `routing` | `attempts_per_target`, `backoff`, breaker `failure_threshold` and `cooldown` |

## Deploy on EKS, AKS or GKE

The chart is published to GHCR as a signed OCI artifact. Start from your cloud's values file
in `deploy/helm/`, and add `--version` to pin a release:

```bash
helm install llm-gateway oci://ghcr.io/muhfawad1/charts/llm-gateway \
  -f deploy/helm/values-eks.yaml   # or values-aks / values-gke
```

To check the chart's signature first:

```bash
cosign verify ghcr.io/muhfawad1/charts/llm-gateway:0.1.4 \
  --certificate-identity-regexp '^https://github.com/MuhFawad1/llm-gateway/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

From a clone, `deploy/helm/llm-gateway` works in place of the OCI reference.

| | EKS | AKS | GKE |
|---|---|---|---|
| Primary upstream | Claude on Bedrock | Azure OpenAI | Claude on Vertex AI |
| Cloud identity | EKS Pod Identity (no annotation needed) | Entra Workload ID (pod label + client-id) | Workload Identity Federation (GSA annotation) |
| Fallback | Claude API | Claude API | Claude API |

The chart runs non-root with a read-only filesystem, all capabilities dropped and no
shell in the image (distroless). It includes an HPA, a PodDisruptionBudget, zone
spreading, a NetworkPolicy (clients by namespace label; the admin port only for
`monitoring`) and an optional ServiceMonitor. It refuses to render without a gateway
config. Each config gets its own immutable ConfigMap, named after a hash of its content,
so a canary or a rollback never hands one ReplicaSet's pods another's config (ADR 0005).
Terminating pods keep serving for five seconds while they leave the Service endpoints,
then drain in-flight requests (ADR 0006).

## Metrics

| Metric | Labels |
|---|---|
| `llm_gateway_requests_total` | team, alias, status |
| `llm_gateway_upstream_requests_total`, `llm_gateway_upstream_duration_seconds` | target, outcome |
| `llm_gateway_tokens_total`, `llm_gateway_cost_usd_total` | team, model (direction) |
| `llm_gateway_fallbacks_total` | from, to |
| `llm_gateway_circuit_open_skips_total` | target |
| `llm_gateway_rejections_total` | team, reason (rpm, daily_tokens, monthly_usd, pii, max_tokens, body_too_large) |
| `llm_gateway_redactions_total` | team, kind |
| `llm_gateway_refusal_fallbacks_total` | model |
| `llm_gateway_cache_lookups_total` | result |
| `llm_gateway_time_to_first_token_seconds` | team, target |

Time to first token is recorded for streamed requests only. It runs from the moment the gateway
receives the request to the first chunk it sends, so it includes redaction, limits, retries and any
fallback: the wait the client actually sees.

## Design decisions

| ADR | Decision |
|---|---|
| [0001](docs/adr/0001-openai-compatible-edge.md) | OpenAI-compatible at the edge; Claude through the official SDK on every cloud |
| [0002](docs/adr/0002-gateway-owned-fallback.md) | The gateway owns retries, fallback and circuit breaking; SDK retries are off |
| [0003](docs/adr/0003-in-memory-limits.md) | In-memory limits per replica now; a shared store for multi-replica exactness |
| [0004](docs/adr/0004-redact-before-egress.md) | Redact or block personal data before it leaves the network |
| [0005](docs/adr/0005-config-per-revision.md) | One immutable ConfigMap per config, so rollbacks restore config too |
| [0006](docs/adr/0006-drain-before-shutdown.md) | Keep serving for a few seconds after termination starts |

## Current limits

- Tool calling is passed through to OpenAI-compatible upstreams, but is not yet
  translated for Claude targets; those requests get a clear 400.
- Rate limits and budgets are per replica (ADR 0003).
- Server-side refusal fallback is enabled on the Claude API only; Bedrock and Vertex AI
  don't offer it.

## Roadmap

- Tool-call translation for Claude targets (OpenAI `tools` / `tool_calls` to Messages API tool use).
- Shared store for limits and budgets (Redis) so they are exact across replicas (ADR 0003).
- OpenTelemetry tracing with the GenAI semantic conventions, one span per upstream attempt.
- Per-team authentication with OIDC tokens (Entra ID, Google, AWS IAM Identity Center) alongside API keys.
- Prompt caching passthrough for Claude (`cache_control`) and cache-hit metrics.
- Clean up config ConfigMaps that no ReplicaSet references any more (ADR 0005).

## Development

```bash
make test    # go test -race
make lint    # golangci-lint
make run     # offline demo
make chart   # helm lint for every cloud
```

CI runs tests with the race detector, golangci-lint, govulncheck, Helm lint and
kubeconform for each cloud, and a container smoke test that checks fallback. It also
blocks fixable critical CVEs with Trivy. Releases publish multi-arch images signed with
cosign, with SBOM and provenance. The chart is pushed to GHCR as a signed OCI artifact and
attached to the release.

## License

[MIT](LICENSE)
