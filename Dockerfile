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
    && mkdir -p /data/posters

WORKDIR /app
COPY --from=builder /parezraw /usr/local/bin/parezraw

ENV PORT=8080 \
    DATA_DIR=/data \
    ENV=production

VOLUME ["/data"]
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/parezraw"]
