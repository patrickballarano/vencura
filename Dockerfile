# syntax=docker/dockerfile:1.7

# go-ethereum's secp256k1 requires CGO. Use Debian, not Alpine.
FROM golang:1.25-bookworm AS builder
WORKDIR /src

# Two-module repo: copy /api first (the service module's replace directive
# points at ../api), then /service. Module downloads cache cleanly across
# both because they share most deps via the Go module cache.
COPY api/go.mod api/go.sum ./api/
COPY service/go.mod service/go.sum ./service/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    cd service && go mod download

COPY api/    ./api/
COPY service/ ./service/

ENV CGO_ENABLED=1 GOOS=linux
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    cd service && go build -trimpath -ldflags="-s -w" -o /out/vencura ./cmd/server

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 1000 --user-group --create-home --home-dir /home/vencura vencura
WORKDIR /app
COPY --from=builder /out/vencura /app/vencura
USER vencura
ENV LISTEN_ADDR=:8080
EXPOSE 8080
ENTRYPOINT ["/app/vencura"]
