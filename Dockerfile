ARG GO_VERSION=1.24.6
FROM registry.access.redhat.com/ubi9/go-toolset:${GO_VERSION} AS builder

USER root
WORKDIR /workspace
COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -buildvcs=false -o /workspace/bin/vp-argocd-plugin ./cmd/generate/

FROM registry.access.redhat.com/ubi9/ubi-minimal:latest

RUN microdnf install -y git helm && microdnf clean all

COPY --from=builder /workspace/bin/vp-argocd-plugin /usr/local/bin/vp-argocd-plugin
COPY plugin.yaml /home/argocd/cmp-server/config/plugin.yaml

USER 999
