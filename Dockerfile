# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/

ARG VERSION=1.0.0
RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/bili-cleaner-node \
    ./cmd/bili-cleaner-node

FROM gcr.io/distroless/static-debian12:nonroot

WORKDIR /app
COPY --from=builder /out/bili-cleaner-node /usr/local/bin/bili-cleaner-node
COPY cloudflare/public/index.html /app/public/index.html
COPY cloudflare/public/privacy.html /app/public/privacy.html

ENV HOST=0.0.0.0 \
    PORT=8787 \
    LG_DB_PATH=/data/laughing-ghost.sqlite \
    STATIC_DIR=/app/public \
    TRUST_PROXY=none \
    READ_ONLY=false \
    LOG_FORMAT=json

VOLUME ["/data"]
EXPOSE 8787

ENTRYPOINT ["/usr/local/bin/bili-cleaner-node"]
CMD ["serve"]
