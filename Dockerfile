# syntax=docker/dockerfile:1.7
# Cross-compiles on the build host, so multi-arch images need no emulation.
# Base images are pinned by digest; Dependabot moves the tag and digest together.
FROM --platform=$BUILDPLATFORM golang:1.27@sha256:6c84d962396dfb090cedb41e7ec9e9f979888641bb159a317a2bcb11c4f99bd5 AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/llm-gateway ./cmd/llm-gateway

# Distroless: no shell or package manager; CA certificates included for TLS to providers.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
LABEL org.opencontainers.image.source="https://github.com/MuhFawad1/llm-gateway" \
      org.opencontainers.image.description="OpenAI-compatible LLM gateway: Claude on Claude API, Bedrock and Vertex AI, plus Azure OpenAI" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /out/llm-gateway /llm-gateway
COPY configs/demo.yaml /etc/llm-gateway/config.yaml
EXPOSE 8080 9090
USER nonroot:nonroot
ENTRYPOINT ["/llm-gateway"]
CMD ["-config", "/etc/llm-gateway/config.yaml"]
