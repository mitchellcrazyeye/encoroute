# syntax=docker/dockerfile:1.7
# Build from the repository root:  docker build -f deploy/Dockerfile -t encoroute .

# ── dashboard ───────────────────────────────────────────────────────────────
FROM node:24-trixie-slim AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ── build ───────────────────────────────────────────────────────────────────
FROM golang:1.27-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
# The dashboard is embedded into the binary.
COPY --from=web /web/dist ./web/dist
ARG VERSION=dev
# CGO stays off for now (pure-Go SQLite). Step 3 turns it on to link libsrt for SRT.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/encoroute ./cmd/encoroute

# ── runtime ─────────────────────────────────────────────────────────────────
FROM debian:trixie-slim
# ffmpeg is used only when a feature truly needs encoding (test pattern, user-chosen transcodes,
# one-time slate conforming, precise clips). Routing itself never invokes it.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata ffmpeg fonts-dejavu-core \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/encoroute /usr/local/bin/encoroute
ENV ENCOROUTE_DATA_DIR=/data \
    ENCOROUTE_HTTP_ADDR=:8080
VOLUME ["/data"]
# 8080 HTTP (behind Caddy) · media ports are opened in Step 3
EXPOSE 8080 1935 1936 8554 8322 8890/udp 8189/udp 8189/tcp
HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=3 CMD ["/usr/local/bin/encoroute", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/encoroute"]
CMD ["serve"]
