# Build stage (repo-root build context)
FROM golang:1.26-alpine AS builder
WORKDIR /src
COPY services/sfpshared /src/services/sfpshared
COPY services/sfp-intel/go.mod services/sfp-intel/go.sum /src/services/sfp-intel/
WORKDIR /src/services/sfp-intel
RUN go mod download
COPY services/sfp-intel /src/services/sfp-intel
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /sfp-intel ./cmd/sfp-intel

FROM alpine:3.24
# T5: 安装 tzdata（trade-exec 亦已内嵌 time/tzdata，双保险），避免时区静默回退 UTC
RUN apk add --no-cache ca-certificates tzdata wget
WORKDIR /app
COPY --from=builder /sfp-intel /app/sfp-intel
ENV LISTEN_ADDR=:8080
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=5s --retries=8 --start-period=10s \
  CMD wget -q --spider http://127.0.0.1:8080/health || exit 1
USER nobody
ENTRYPOINT ["/app/sfp-intel"]
