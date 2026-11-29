# ADR 0004: Redact or block personal data before it leaves the network

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

Applications paste customer data into prompts: emails, phone numbers, sometimes card
numbers. Under PCI DSS and GLBA, sending card data or customer identifiers to a model
provider can put the provider in scope, or be a reportable incident. Asking every
application team to sanitise prompts correctly does not scale.

## Decision

- The gateway scans the text of every message before any upstream call. Each team sets
  a policy: `redact` (default) replaces values with `[REDACTED:<KIND>]`, `block` rejects
  the request with the kinds found, `off` is for teams with their own controls.
- Detected kinds: card numbers (Luhn-validated, so order IDs and timestamps pass
  untouched), US SSNs, email addresses, phone numbers and AWS access keys. Card numbers
  are matched before phone numbers so digit runs are not split.
- Redaction counts are metrics by team and kind. The values themselves are never logged.

## Consequences

- A uniform, auditable control at one choke point, regardless of which provider or
  cloud serves the request.
- Pattern matching misses free-text identifiers (names, addresses). Teams with that risk
  use `block` with an upstream classifier (Amazon Comprehend, Azure AI Language, Google
  Sensitive Data Protection) as a follow-up; the redaction stage is the extension point.
- Redaction changes the prompt, so cached responses and evaluations see the redacted
  text, which is what the provider saw.
