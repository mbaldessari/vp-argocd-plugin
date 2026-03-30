ARG GO_VERSION=1.24.6
FROM registry.access.redhat.com/ubi9/go-toolset:${GO_VERSION} AS builder

WORKDIR /workspace

# Copy patterns-operator dependency (needed for the replace directive during build)
#COPY patterns-operator/ /workspace/patterns-operator/

# Copy plugin source
COPY ../vp-argocd-plugin/ /workspace/vp-argocd-plugin/

WORKDIR /workspace/vp-argocd-plugin
RUN CGO_ENABLED=0 GOOS=linux go build -o /vp-argocd-plugin ./cmd/generate/

FROM registry.access.redhat.com/ubi9/ubi-minimal:latest

RUN microdnf install -y git helm && microdnf clean all

COPY --from=builder /vp-argocd-plugin /usr/local/bin/vp-argocd-plugin
COPY plugin.yaml /home/argocd/cmp-server/config/plugin.yaml

USER 999
