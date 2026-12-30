# syntax=docker/dockerfile:1
# Standalone cross-oracle test image:
# - petabyt/libpict C PTP/IP client oracle (pinned c6a02bc + documented PTP_IP send dispatch patch)
# - libgphoto2 `gphoto2` CLI (Debian bookworm package) for the ptpip: PTP/IP oracle
# - Toxiproxy fault-injection server + Wireshark tshark + tcpdump + Go toolchain

FROM docker.io/library/golang:1.27.5 AS gobuild
RUN GOBIN=/out CGO_ENABLED=0 go install github.com/Shopify/toxiproxy/v2/cmd/server@v2.13.0 \
    && mv /out/server /out/toxiproxy-server

FROM docker.io/library/debian:bookworm-slim AS cbuild
ARG LIBPICT_COMMIT=c6a02bcff6e2283783695eb6e5cdf9e6201bcf3d
ARG LIBPICT_SHA256=f86d7df8c25d531ad5ba3b436f7c5b70681265148d514e718dd99423986429aa

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        build-essential cmake ninja-build pkg-config curl ca-certificates patch \
        libusb-1.0-0-dev libexif-dev libjpeg-dev \
    && rm -rf /var/lib/apt/lists/*

# Build petabyt/libpict static (TCP only, no libusb backend) plus our C PTP/IP oracle client.
COPY libpict-ptpip.patch /tmp/libpict-ptpip.patch
COPY pict_client.c /tmp/pict_client.c
RUN curl -fsSL -o /tmp/libpict.tar.gz "https://codeload.github.com/petabyt/libpict/tar.gz/${LIBPICT_COMMIT}" \
    && echo "${LIBPICT_SHA256}  /tmp/libpict.tar.gz" | sha256sum -c - \
    && mkdir -p /src/libpict && tar -xzf /tmp/libpict.tar.gz -C /src/libpict --strip-components=1 \
    && cd /src/libpict && patch -p1 --forward < /tmp/libpict-ptpip.patch \
    && cmake -S /src/libpict -B /src/libpict/build -G Ninja \
        -DCMAKE_BUILD_TYPE=Release \
        -DPTP_NO_USB=ON -DPTP_USE_LIBUSB=OFF \
        -DPTP_INCLUDE_BIND=OFF -DPTP_INCLUDE_CLI=OFF -DPTP_INCLUDE_EXAMPLES=OFF \
    && cmake --build /src/libpict/build --target libpict -j 4 \
    && cc -O2 -Wall -Wextra -Werror -I/src/libpict/src /tmp/pict_client.c \
        /src/libpict/build/libpict.a -lpthread -lm -o /tmp/pict-client-bin

FROM docker.io/library/python:3.12-slim-bookworm
COPY --from=gobuild /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:/usr/local/bin:$PATH
ENV GOPATH=/tmp/gopath GOCACHE=/tmp/gocache CGO_ENABLED=1

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        curl ca-certificates tshark tcpdump gphoto2 gcc libc6-dev \
        libusb-1.0-0 libexif12 libjpeg62-turbo \
    && rm -rf /var/lib/apt/lists/*

COPY --from=gobuild /out/toxiproxy-server /usr/local/bin/toxiproxy-server
COPY --from=cbuild /tmp/pict-client-bin /usr/local/bin/pict-client

# Smoke-verify oracle binaries exist and load shared libraries cleanly.
RUN ldd /usr/local/bin/pict-client | grep -q 'not found' && exit 1 || true
RUN pict-client 2>&1 | grep -q 'usage: pict-client'
RUN gphoto2 --version | head -1 | grep -q 'gphoto2'
RUN gphoto2 --list-ports 2>/dev/null | grep -q 'ptpip:'

WORKDIR /work
