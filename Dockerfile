# syntax=docker/dockerfile:1

# Stage 1: build the SPA once on the build host (output is architecture independent).
FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src/web
RUN corepack enable
COPY web/package.json web/pnpm-lock.yaml ./
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

# Stage 2: cross-compile a static Go binary with the SPA embedded (no CGO).
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS server
ARG TARGETOS
ARG TARGETARCH
ENV GOTOOLCHAIN=auto
WORKDIR /src/server
COPY server/go.mod server/go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY server/ ./
COPY --from=web /src/web/dist/ ./web/static/dist/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -o /out/my-library ./cmd/my-library

# Stage 3: small runtime. ca-certificates for provider HTTPS, tzdata for local dates,
# yt-dlp for YouTube subtitles (AI summary; run only on request, with --no-cache-dir
# and a temp dir under /tmp, the only writable path besides /data).
FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata yt-dlp \
 && addgroup -g 10001 -S app \
 && adduser -u 10001 -S -G app -h /data -s /sbin/nologin app \
 && mkdir -p /data \
 && chown app:app /data
COPY --from=server /out/my-library /usr/local/bin/my-library
ENV DATA_DIR=/data \
    PORT=8080
USER 10001:10001
VOLUME ["/data"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/my-library", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/my-library"]
