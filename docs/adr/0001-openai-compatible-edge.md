# ADR 0001: OpenAI-compatible at the edge; Claude through the official SDK

- **Status:** Accepted
- **Date:** 2026-11-29

## Context

Applications already use OpenAI-style SDKs and agent frameworks that speak the Chat
Completions format. The organisation runs Claude on three platforms (Claude API, Amazon
Bedrock, Vertex AI) plus Azure OpenAI and self-hosted models. Each has its own wire
format and authentication.

## Decision

- Clients speak one format: OpenAI Chat Completions. Moving an application onto the
  gateway means changing `base_url` and the key, nothing else.
- Claude targets use the official Anthropic Go SDK with each platform's dedicated client
  (`anthropic.NewClient`, `bedrock.NewMantleClient`, `vertex.WithGoogleAuth`), so
  request signing, credentials and wire details come from the vendor library rather
  than hand-written HTTP.
- OpenAI-compatible targets are passthrough: the client body is forwarded with only
  `model` and the (redacted) `messages` replaced, so new parameters work without
  gateway changes.
- Sampling parameters (`temperature`, `top_p`) are not forwarded to Claude, because
  current models reject them. `reasoning_effort` maps to the Messages API `effort`.

## Consequences

- One integration for every application; providers can be swapped per alias in config.
- Translation is the main maintenance cost. Tool-call translation for Claude targets is
  deliberately not in the first version; such requests fail clearly instead of
  half-working.
