# The build stage runs on the builder's own platform and cross-compiles, and the
# final stage runs nothing, so building for several platforms needs no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.25@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS TARGETARCH
ARG VERSION=dev COMMIT=unknown DATE=unknown
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w -X main.version=$VERSION -X main.commit=$COMMIT -X main.date=$DATE" \
      -o /out/enterprise-approval-engine ./cmd/action

FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/enterprise-approval-engine /usr/local/bin/enterprise-approval-engine
# Runs as root because GitHub requires it: the runner's output files are
# mounted into the container and only root can write to them.
ENTRYPOINT ["/usr/local/bin/enterprise-approval-engine"]
