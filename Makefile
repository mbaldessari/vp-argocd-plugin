BINARY := vp-argocd-plugin
IMG ?= quay.io/validatedpatterns/vp-argocd-plugin:latest

.PHONY: build test clean docker-build docker-push

build:
	CGO_ENABLED=0 go build -o $(BINARY) ./cmd/generate/

test:
	go test ./...

clean:
	rm -f $(BINARY)

docker-build:
	podman build -t $(IMG) .

docker-push: docker-build
	podman push $(IMG)
