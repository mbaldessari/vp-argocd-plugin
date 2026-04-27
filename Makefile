BINARY := vp-argocd-plugin
COVERAGE_THRESHOLD ?= 30
GOLANGCI_IMG ?= docker.io/golangci/golangci-lint
GOLANGCI_VERSION ?= 2.11.3
IMG ?= quay.io/rhn_support_mbaldess/vp-argocd-plugin:latest
GIT_COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
LDFLAGS := -X main.gitCommit=$(GIT_COMMIT)

.PHONY: help build test test-integration test-all test-coverage golangci-lint clean docker-build docker-push

help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Build

build: ## Build the plugin binary.
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/generate/

clean: ## Remove the built binary.
	rm -f $(BINARY)

##@ Test

test-unit: ## Run unit tests.
	go test ./...

test-integration: ## Run integration tests (requires helm).
	go test -tags=integration -count=1 -v ./cmd/generate/

test-coverage: ## Run unit tests and verify coverage meets threshold (COVERAGE_THRESHOLD=30).
	@echo "Coverage threshold: $(COVERAGE_THRESHOLD)%"
	@go test -coverprofile=coverage.out ./... && \
	total=$$(go tool cover -func=coverage.out | awk '/^total:/ {print $$3}' | tr -d '%') && \
	echo "Total coverage: $${total}%" && \
	if [ $$(echo "$${total} < $(COVERAGE_THRESHOLD)" | bc) -eq 1 ]; then \
		echo "FAIL: coverage $${total}% is below threshold $(COVERAGE_THRESHOLD)%"; \
		exit 1; \
	else \
		echo "OK: coverage meets threshold"; \
	fi

golangci-lint: ## Run golangci-lint via container.
	podman run --pull=newer --rm -v $(PWD):/app:rw,z -w /app $(GOLANGCI_IMG):v$(GOLANGCI_VERSION) golangci-lint run -v

test: test-unit test-integration ## Run unit and integration tests.

##@ Container

docker-build: ## Build the container image.
	podman build --build-arg GIT_COMMIT=$(GIT_COMMIT) -t $(IMG) .

docker-push: docker-build ## Build and push the container image, then display the immutable digest reference.
	@echo "Pushing image: $(IMG)"
	@DIGEST_FILE=$$(mktemp) && \
	 podman push --digestfile $$DIGEST_FILE $(IMG) && \
	 REPO_WITHOUT_TAG=$$(echo $(IMG) | sed 's/:[^:]*$$//') && \
	 DIGEST=$$(cat $$DIGEST_FILE) && \
	 echo "Image pushed successfully!" && \
	 echo "Full image reference with digest: $$REPO_WITHOUT_TAG@$$DIGEST" && \
	 rm -f $$DIGEST_FILE
