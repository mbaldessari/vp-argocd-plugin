ARG GO_VERSION=1.24.6
FROM registry.access.redhat.com/ubi9/go-toolset:${GO_VERSION} AS builder

USER root
WORKDIR /workspace
COPY . .

ARG GIT_COMMIT=unknown
RUN CGO_ENABLED=0 GOOS=linux go build -buildvcs=false \
    -ldflags "-X main.gitCommit=${GIT_COMMIT}" \
    -o /workspace/bin/vp-argocd-plugin ./cmd/generate/

FROM registry.access.redhat.com/ubi9/ubi-minimal:latest

RUN microdnf install -y git tar gzip && microdnf clean all && \
    curl -fsSL https://get.helm.sh/helm-v3.18.6-linux-amd64.tar.gz | tar xz -C /usr/local/bin --strip-components=1 linux-amd64/helm

COPY --from=builder /workspace/bin/vp-argocd-plugin /usr/local/bin/vp-argocd-plugin
COPY plugin.yaml /home/argocd/cmp-server/config/plugin.yaml

USER 999
