FROM --platform=$BUILDPLATFORM node:24-trixie-slim AS web
WORKDIR /src/web

COPY web/package.json web/pnpm-lock.yaml ./
RUN corepack enable && pnpm install --frozen-lockfile

COPY web/ ./
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.27.1-trixie AS build
WORKDIR /src

ARG GOPROXY=https://proxy.golang.org,direct
COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY web/embed.go ./web/embed.go
COPY --from=web /src/web/dist ./web/dist

ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/amber ./cmd/amber

FROM debian:trixie-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        chromium-headless-shell \
        ca-certificates \
        fonts-noto-cjk \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 amber \
    && useradd --uid 10001 --gid 10001 --create-home amber \
    && install -d -o amber -g amber -m 0700 /data

COPY --from=build /out/amber /usr/local/bin/amber

ENV HOME=/home/amber \
    AMBER_LISTEN=0.0.0.0:8080 \
    AMBER_DATA_DIR=/data
VOLUME /data
EXPOSE 8080
USER amber
ENTRYPOINT ["/usr/local/bin/amber"]
CMD ["serve"]
