# Image for the piri Argo CD sidecar: just the piri binary. The sidecar's
# entrypoint (argocd-cmp-server) comes from Argo CD's shared var-files volume.
#
#   docker build -f deploy/argocd/Dockerfile -t <registry>/piri-argocd:<version> .
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=0.1.0-dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-X piri.dev/piri/internal/version.Version=${VERSION}" -o /piri ./cmd/piri

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /piri /usr/local/bin/piri
# Argo CD runs plugin sidecars as user 999.
USER 999
