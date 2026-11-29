# syntax=docker/dockerfile:1.7
# Cross-compiles on the build host, so multi-arch images need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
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
FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.source="https://github.com/MuhFawad1/llm-gateway" \
      org.opencontainers.image.description="OpenAI-compatible LLM gateway: Claude on Claude API, Bedrock and Vertex AI, plus Azure OpenAI" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /out/llm-gateway /llm-gateway
COPY configs/demo.yaml /etc/llm-gateway/config.yaml
EXPOSE 8080 9090
USER nonroot:nonroot
ENTRYPOINT ["/llm-gateway"]
CMD ["-config", "/etc/llm-gateway/config.yaml"]
