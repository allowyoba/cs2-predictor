# syntax=docker/dockerfile:1
#
# BuildKit is required for the cache and secret mounts below. Install buildx when the
# local Docker setup doesn't include it.
#
# Pass credentials as build secrets, never ARG or ENV, which can expose them in image
# history. For private dependencies, use --secret id=netrc,src=... with docker buildx
# build.
#
# The optional secret mount exists only during its RUN step and isn't copied into a
# layer. Public dependencies don't need it.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build

WORKDIR /src

# Dependencies resolve in their own layer, so editing Go source doesn't
# re-download the module graph. Both mounts are caches shared between
# builds instead of image content: nothing they hold ends up shipped.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=secret,id=netrc,target=/root/.netrc \
    go mod download

# Named directories rather than `COPY . .`: what reaches the build stage
# is then decided here, in the file itself, and doesn't depend on an
# ignore file being picked up correctly. A stray .env or key in the
# working tree can't end up in a layer even if the context filter is
# bypassed. Both directories hold embedded assets as well as Go sources —
# the SQL migrations and the i18n property files.
COPY cmd ./cmd
COPY internal ./internal

# Build metadata, reported by GET /version. Public values are the only
# kind an ARG may ever carry — see the note at the top of this file.
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_TIME=unknown
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildTime=${BUILD_TIME}" \
    -o /out/cybersport-predictor ./cmd/bot

FROM alpine:3.25

# curl backs the HEALTHCHECK below, ca-certificates the outbound HTTPS
# calls to Telegram and PandaScore, tzdata the IANA zone names chats
# store as their timezone and the binary resolves at runtime.
RUN apk upgrade --no-cache && \
    apk add --no-cache ca-certificates curl tzdata \
        "libcrypto3>=3.5.10-r0" "libssl3>=3.5.10-r0" && \
    adduser -D -u 10001 app

WORKDIR /app
COPY --from=build /out/cybersport-predictor /app/cybersport-predictor
COPY internal/platform/matchcard/assets/OFL.txt internal/platform/matchcard/assets/NOTICE.md /usr/share/licenses/noto-cjk/
USER app
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=5 \
    CMD curl --fail --silent http://localhost:8080/healthz/live || exit 1
ENTRYPOINT ["/app/cybersport-predictor"]
