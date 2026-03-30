BINARY := vp-argocd-plugin
IMG ?= quay.io/rhn_support_mbaldess/vp-argocd-plugin:latest
GIT_COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
LDFLAGS := -X main.gitCommit=$(GIT_COMMIT)

.PHONY: help build test test-integration test-all clean docker-build docker-push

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

test: test-unit test-integration ## Run unit and integration tests.

##@ Container

docker-build: ## Build the container image.
	podman build --build-arg GIT_COMMIT=$(GIT_COMMIT) -t $(IMG) .

docker-push: docker-build ## Build and push the container image.
	podman push $(IMG)
