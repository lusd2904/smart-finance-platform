# Build with compose context: . (repo root). go.mod replace points at
# ../../services/{quantfactor,sfpshared,klineread}.
FROM golang:1.26-alpine AS build
WORKDIR /src/workers/notify-worker
COPY workers/notify-worker/go.mod workers/notify-worker/go.sum ./
COPY services/quantfactor /src/services/quantfactor
COPY services/sfpshared /src/services/sfpshared
COPY services/klineread /src/services/klineread
RUN go mod download
COPY workers/notify-worker .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /notify-worker ./cmd/notify-worker

FROM alpine:3.24
RUN apk add --no-cache ca-certificates tzdata wget
WORKDIR /app
COPY --from=build /notify-worker /app/notify-worker
ENV WORKER_PORT=9096
EXPOSE 9096
# E4f: 镜像自带健康检查（compose 中亦有 readyz 检查）
HEALTHCHECK --interval=15s --timeout=5s --retries=12 --start-period=20s \
  CMD wget -q -O- http://127.0.0.1:9096/health >/dev/null || exit 1
USER 65532:65532
CMD ["/app/notify-worker"]
