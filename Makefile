.DEFAULT_GOAL := help

help: ## Show targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}'

test: ## Tests with the race detector
	go test -race -count=1 ./...

lint: ## golangci-lint
	golangci-lint run ./...

run: ## Run with the offline demo config (mock upstreams)
	go run ./cmd/llm-gateway -config configs/demo.yaml

image: ## Build the container image
	docker build -t llm-gateway:dev .

chart: ## Lint and render the Helm chart for every cloud
	@for c in eks aks gke; do helm lint deploy/helm/llm-gateway -f deploy/helm/values-$$c.yaml; done

.PHONY: help test lint run image chart
