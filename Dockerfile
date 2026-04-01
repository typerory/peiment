# ── Stage 1: Build ────────────────────────────────────────────────────────────
FROM golang:1.22-alpine AS builder

WORKDIR /src

# Cache module downloads before copying source
COPY go.mod go.sum* ./
RUN go mod download

# Copy source and build a fully-static binary
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags="-s -w" -o /peiment ./cmd/proxy

# ── Stage 2: Runtime ──────────────────────────────────────────────────────────
# alpine (~7 MB) gives us wget for healthchecks while staying small
FROM alpine:3.20

RUN apk add --no-cache ca-certificates wget

COPY --from=builder /peiment /peiment

# Proxy and dashboard ports
EXPOSE 8080 8081

ENTRYPOINT ["/peiment"]
