# Build with compose context: . (repo root). go.mod replace points at
# ../../services/{quantfactor,sfpshared,klineread}.
FROM golang:1.24-alpine AS build
WORKDIR /src/workers/notify-worker
COPY workers/notify-worker/go.mod workers/notify-worker/go.sum ./
COPY services/quantfactor /src/services/quantfactor
COPY services/sfpshared /src/services/sfpshared
COPY services/klineread /src/services/klineread
RUN go mod download
COPY workers/notify-worker .
RUN CGO_ENABLED=0 go build -o /notify-worker ./cmd/notify-worker

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata wget
WORKDIR /app
COPY --from=build /notify-worker /app/notify-worker
ENV WORKER_PORT=9096
EXPOSE 9096
USER 65532:65532
CMD ["/app/notify-worker"]
