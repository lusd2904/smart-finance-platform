# syntax=docker/dockerfile:1

# Build stage (repo-root build context)
FROM golang:1.26-alpine AS build
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY services/sfpshared /src/services/sfpshared
COPY services/sfp-scheduler/go.mod services/sfp-scheduler/go.sum /src/services/sfp-scheduler/
WORKDIR /src/services/sfp-scheduler
RUN go mod download
COPY services/sfp-scheduler /src/services/sfp-scheduler
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/sfp-scheduler ./cmd/sfp-scheduler

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata wget
WORKDIR /app
COPY --from=build /out/sfp-scheduler /app/sfp-scheduler
ENV SCHEDULER_PORT=9098
ENV TZ=Asia/Shanghai
ENV SCHEDULER_TZ=Asia/Shanghai
EXPOSE 9098
HEALTHCHECK --interval=15s --timeout=5s --retries=12 --start-period=20s \
  CMD wget -q -O- http://127.0.0.1:9098/health >/dev/null || exit 1
USER nobody
ENTRYPOINT ["/app/sfp-scheduler"]
