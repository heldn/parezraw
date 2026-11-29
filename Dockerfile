# Build stage
FROM golang:alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w -X main.buildStamp=$(date +%Y%m%d%H%M%S)" -o /parezraw ./cmd/server

# Runtime stage
FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S parezraw && adduser -S -G parezraw parezraw \
    && mkdir -p /data/posters /data/pending \
    && chown -R parezraw:parezraw /data

WORKDIR /app
COPY --from=builder /parezraw /usr/local/bin/parezraw

ENV PORT=8080 \
    DATA_DIR=/data \
    ENV=production

# Run unprivileged; /data is writable by the parezraw user (named volumes
# inherit this ownership on first use).
USER parezraw

VOLUME ["/data"]
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/parezraw"]
