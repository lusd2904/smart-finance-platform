# Build with compose context: . (repo root). go.mod replace points at
# ../../services/{klineread,trade-exec,quantfactor,sfpshared}.
FROM golang:1.24-alpine AS build
WORKDIR /src/workers/quant-worker
COPY workers/quant-worker/go.mod workers/quant-worker/go.sum ./
COPY services/klineread /src/services/klineread
COPY services/trade-exec /src/services/trade-exec
COPY services/quantfactor /src/services/quantfactor
COPY services/sfpshared /src/services/sfpshared
RUN go mod download
COPY workers/quant-worker .
RUN CGO_ENABLED=0 go build -o /quant-worker ./cmd/quant-worker

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata wget
WORKDIR /app
COPY --from=build /quant-worker /app/quant-worker
ENV WORKER_PORT=9097
EXPOSE 9097
USER 65532:65532
CMD ["/app/quant-worker"]
