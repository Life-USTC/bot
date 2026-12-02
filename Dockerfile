FROM golang:1.26-bookworm AS build

WORKDIR /src
ENV GOPROXY=https://mirrors.aliyun.com/goproxy/,direct
COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG BOT_BUILD_VERSION=dev
RUN CGO_ENABLED=1 make build \
	BUILD_FLAGS=-trimpath \
	BUILD_LDFLAGS='-s -w' \
	BUILD_REVISION="$BOT_BUILD_VERSION" \
	BUILD_MODIFIED= \
	BUILD_OUTPUT=/out/life-ustc-bot \
	BUILD_PACKAGE=./cmd/life-ustc-bot

FROM debian:bookworm-slim

COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/

RUN sed -i 's|deb.debian.org|mirrors.ustc.edu.cn|g; s|security.debian.org|mirrors.ustc.edu.cn|g' /etc/apt/sources.list.d/debian.sources \
	&& apt-get update \
	&& apt-get install -y --no-install-recommends fonts-firacode fonts-noto-cjk fonts-noto-cjk-extra \
	&& rm -rf /var/lib/apt/lists/* \
	&& mkdir -p /data \
	&& chown 10001:10001 /data

WORKDIR /app
COPY --from=build /out/life-ustc-bot /usr/local/bin/life-ustc-bot

ARG BOT_BUILD_VERSION=dev
LABEL org.opencontainers.image.revision=$BOT_BUILD_VERSION
ENV BOT_DB_PATH=/data/life-ustc-bot.db BOT_BUILD_VERSION=$BOT_BUILD_VERSION

USER 10001:10001
ENTRYPOINT ["life-ustc-bot"]
