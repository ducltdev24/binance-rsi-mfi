# syntax=docker/dockerfile:1

# ---- build ----------------------------------------------------------------
# The project has no external dependencies, so there is nothing to download:
# the whole source tree goes in and two static binaries come out (scanner =
# CLI, web = dashboard; the dashboard's assets are embedded in the binary).
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

# ---- test -----------------------------------------------------------------
# Built only on demand: docker build --target test .
FROM build AS test
RUN go vet ./... && go test ./...

# ---- runtime --------------------------------------------------------------
# ca-certificates is required: every Binance call goes over HTTPS.
# tzdata makes the timestamps in the report follow TZ instead of always UTC.
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 10001 scanner \
    && mkdir -p /out && chown scanner:scanner /out
COPY --from=build /out/scanner /usr/local/bin/scanner
COPY --from=build /out/web /usr/local/bin/web
USER scanner
WORKDIR /out
EXPOSE 8080

# CLI by default; the dashboard runs with `--entrypoint web` (see compose).
ENTRYPOINT ["scanner"]
# Default scan; any argument passed to `docker run` replaces this.
CMD ["-min-confirm", "2"]
