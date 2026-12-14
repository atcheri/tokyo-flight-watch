# Shared Telegram bot. Build: docker build -t flight-watch-bot .
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Coolify passes the deployed commit as SOURCE_COMMIT; it is logged and shown by /healthz.
ARG SOURCE_COMMIT=""
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${SOURCE_COMMIT}" -o /bot ./cmd/bot && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /bot /bot
# Owned by the nonroot user so a fresh named volume is writable.
COPY --from=build --chown=65532:65532 /out/data /data
VOLUME /data
ENV DATA_DIR=/data HEALTH_ADDR=:8080
EXPOSE 8080
HEALTHCHECK --interval=1m --timeout=10s --start-period=30s --retries=3 CMD ["/bot", "-healthcheck"]
ENTRYPOINT ["/bot"]
