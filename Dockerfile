# syntax=docker/dockerfile:1

# Build stage: Go 1.26 matches go.mod, and CGO stays off because the SQLite
# driver (glebarez/modernc) is pure Go. -trimpath keeps host paths out of the
# binary so the image is reproducible.
ARG GO_VERSION=1.26
ARG ALPINE_VERSION=3.22

FROM golang:${GO_VERSION}-alpine AS build

WORKDIR /src

# Version metadata is injected with -X and also lands in the OCI labels, so
# /api/version and the image label always agree (ADR-0012 D3).
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILT_AT=unknown

ENV CGO_ENABLED=0

# Module cache first: go.mod/go.sum change far less often than the sources.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN go build -trimpath \
        -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.builtAt=${BUILT_AT}" \
        -o /out/eino-agent-server ./cmd/server \
 && go build -trimpath \
        -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.builtAt=${BUILT_AT}" \
        -o /out/eino-agent-tokenctl ./cmd/tokenctl

# Runtime stage: alpine, not scratch/distroless — terminal_exec really runs
# `sh -c` (internal/tool/terminal_sandbox.go), and busybox supplies both /bin/sh
# and the wget used by HEALTHCHECK. ca-certificates is needed for the model and
# embedding APIs; tzdata keeps daily quota windows in local time.
FROM alpine:${ALPINE_VERSION}

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILT_AT=unknown

LABEL org.opencontainers.image.title="eino-agent" \
      org.opencontainers.image.description="Agent service with sessions, quota, RAG, MCP, skills, telemetry and token revocation" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}"

RUN apk add --no-cache ca-certificates tzdata \
 && addgroup -S -g 10001 eino-agent \
 && adduser -S -D -H -u 10001 -G eino-agent -h /app -s /sbin/nologin eino-agent \
 && mkdir -p /app /data /workspace \
 && chown -R eino-agent:eino-agent /app /data /workspace

COPY --from=build /out/eino-agent-server /usr/local/bin/eino-agent-server
COPY --from=build /out/eino-agent-tokenctl /usr/local/bin/eino-agent-tokenctl
COPY config.yaml /app/config.yaml

# The defaults point at the container layout; Compose overrides them with the
# same values, so `docker run` without extra flags also works.
ENV CONFIG_PATH=/app/config.yaml \
    SERVER_ADDR=0.0.0.0:8088 \
    SQLITE_PATH=/data/agent.db \
    WORKSPACE_ROOT=/workspace

# /data and /workspace are owned by 10001 in the image; a fresh named volume
# inherits that ownership, and the bind-mounted workspace must be writable by
# the same uid (see README's container limitations).
USER eino-agent
WORKDIR /app
EXPOSE 8088

# The port comes from SERVER_ADDR, never a hardcoded 8088.
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${SERVER_ADDR##*:}/healthz" || exit 1

ENTRYPOINT ["/usr/local/bin/eino-agent-server"]
