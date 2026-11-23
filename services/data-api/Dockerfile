# Build stage
FROM golang:1.26-alpine AS builder
WORKDIR /src/services/data-api
COPY services/data-api/go.mod services/data-api/go.sum ./
COPY services/klineread /src/services/klineread
COPY services/market-read /src/services/market-read
COPY services/quantfactor /src/services/quantfactor
COPY services/sfpshared /src/services/sfpshared
COPY services/trade-exec /src/services/trade-exec
RUN go mod download
COPY services/data-api .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /data-api ./cmd/data-api

# Runtime
FROM alpine:3.20
# T5: 安装 tzdata（trade-exec 亦已内嵌 time/tzdata，双保险），避免时区静默回退 UTC
RUN apk add --no-cache ca-certificates tzdata wget
WORKDIR /app
COPY --from=builder /data-api /app/data-api
ENV LISTEN_ADDR=:8081
EXPOSE 8081
HEALTHCHECK --interval=15s --timeout=5s --retries=8 --start-period=10s \
  CMD wget -q --spider http://127.0.0.1:8081/health || exit 1
USER nobody
ENTRYPOINT ["/app/data-api"]
