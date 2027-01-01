# SPDX-License-Identifier: MIT
# Copyright (C) 2026 The go-zendure2mqtt Authors.
# Multi-stage build for go-zendure2mqtt.
#
# CGO is disabled so the resulting binary is statically linked against
# Go's net package — that means the runtime image can be distroless,
# carrying no shell, no package manager and no userland to attack.
#
# zendure.yaml, the operator-editable property catalog, is copied alongside
# the binary and deliberately NOT embedded, so it can be overridden via a
# bind-mount without rebuilding.

# ---------- Stage 1: build ----------
FROM golang:1.27.5-alpine AS builder
WORKDIR /src

# Cache go.mod / go.sum separately so unrelated source edits don't
# bust the dependency-download layer.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

ENV CGO_ENABLED=0
RUN go build -trimpath \
      -ldflags="-s -w \
        -X github.com/SukramJ/go-zendure2mqtt/internal/version.Version=${VERSION} \
        -X github.com/SukramJ/go-zendure2mqtt/internal/version.Commit=${COMMIT} \
        -X github.com/SukramJ/go-zendure2mqtt/internal/version.BuildDate=${BUILD_DATE}" \
      -o /out/zendure2mqtt ./cmd/zendure2mqtt && \
    go build -trimpath \
      -ldflags="-s -w \
        -X github.com/SukramJ/go-zendure2mqtt/internal/version.Version=${VERSION} \
        -X github.com/SukramJ/go-zendure2mqtt/internal/version.Commit=${COMMIT} \
        -X github.com/SukramJ/go-zendure2mqtt/internal/version.BuildDate=${BUILD_DATE}" \
      -o /out/zendure2mqtt-util ./cmd/zendure2mqtt-util && \
    mkdir /out/data

# ---------- Stage 2: runtime ----------
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app

# Binaries + YAML assets — the daemon reads zendure.yaml from its working
# directory (the --catalog default), which is /app.
COPY --from=builder /out/zendure2mqtt /out/zendure2mqtt-util /app/
COPY --from=builder /src/zendure.yaml /src/config-template.yaml /app/
COPY --from=builder /src/LICENSE /src/THIRD-PARTY-NOTICES.md /app/
COPY --from=builder /src/licenses /app/licenses

# /config is the canonical mount point for the operator's config.yaml.
# XDG_CONFIG_HOME steers config.Locate at the mount: with `docker run -v
# ./my-config:/config:ro` it reads my-config/zendure2mqtt/config.yaml.
# /data is what the daemon writes: the evcc battery mode and the diagnostic
# reports. It belongs to the user the daemon runs as, and a new named volume
# takes that over.
COPY --from=builder --chown=nonroot:nonroot /out/data /data
VOLUME ["/config", "/data"]
ENV XDG_CONFIG_HOME=/config \
    ZENDURE_DATA_DIR=/data

# Diagnostic web UI. When enabled set WEB_BIND to
# 0.0.0.0:8080 (the 127.0.0.1 default is unreachable from outside the
# container) and publish the port with `docker run -p 8080:8080`.
EXPOSE 8080

USER nonroot:nonroot
ENTRYPOINT ["/app/zendure2mqtt"]
