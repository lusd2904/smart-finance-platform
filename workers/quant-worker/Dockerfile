# Build with compose context: . (repo root). go.mod replace points at
# ../../services/{klineread,trade-exec,quantfactor,sfpshared}.
FROM golang:1.26-alpine AS build
WORKDIR /src/workers/quant-worker
COPY workers/quant-worker/go.mod workers/quant-worker/go.sum ./
COPY services/klineread /src/services/klineread
COPY services/trade-exec /src/services/trade-exec
COPY services/quantfactor /src/services/quantfactor
COPY services/sfpshared /src/services/sfpshared
RUN go mod download
COPY workers/quant-worker .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /quant-worker ./cmd/quant-worker

FROM alpine:3.24
RUN apk add --no-cache ca-certificates tzdata wget
WORKDIR /app
COPY --from=build /quant-worker /app/quant-worker
ENV WORKER_PORT=9097
EXPOSE 9097
# E4f: 镜像自带健康检查（compose 中亦有 readyz 检查）
HEALTHCHECK --interval=15s --timeout=5s --retries=12 --start-period=20s \
  CMD wget -q -O- http://127.0.0.1:9097/health >/dev/null || exit 1
USER 65532:65532
CMD ["/app/quant-worker"]
