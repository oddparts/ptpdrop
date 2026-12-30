# syntax=docker/dockerfile:1
# Cross-oracle test image:
# - Python + six + pinned matlupi/airnef (PTP/IP client oracle)
# - petabyt/vcam (pinned virtual Canon camera responder, models canon_5d3 and canon_g7x3)
# - petabyt/libpict C PTP/IP client oracle (pict-client)
# - Toxiproxy fault-injection server + Wireshark tshark + tcpdump + Go toolchain

FROM docker.io/library/golang:1.27.5 AS gobuild
RUN GOBIN=/out CGO_ENABLED=0 go install github.com/Shopify/toxiproxy/v2/cmd/server@v2.13.0 \
    && mv /out/server /out/toxiproxy-server

FROM docker.io/library/debian:bookworm-slim AS cbuild
ARG VCAM_COMMIT=86ae795959d44ac88017e05b109d39c717583170
ARG VCAM_SHA256=10b2690baae339a9fa8deacef8a0aaccfa94d6e450da01a361ed71b2a6a50abc
ARG LIBPICT_COMMIT=c6a02bcff6e2283783695eb6e5cdf9e6201bcf3d
ARG LIBPICT_SHA256=f86d7df8c25d531ad5ba3b436f7c5b70681265148d514e718dd99423986429aa

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        build-essential cmake ninja-build pkg-config curl ca-certificates patch \
        libusb-1.0-0-dev libexif-dev libjpeg-dev \
    && rm -rf /var/lib/apt/lists/*

# Build petabyt/vcam (virtual Canon responder).
COPY vcam-fixes.patch /tmp/vcam-fixes.patch
RUN curl -fsSL -o /tmp/vcam.tar.gz "https://codeload.github.com/petabyt/vcam/tar.gz/${VCAM_COMMIT}" \
    && echo "${VCAM_SHA256}  /tmp/vcam.tar.gz" | sha256sum -c - \
    && mkdir -p /src/vcam && tar -xzf /tmp/vcam.tar.gz -C /src/vcam --strip-components=1 \
    && patch -d /src/vcam -p1 --batch < /tmp/vcam-fixes.patch \
    && cmake -S /src/vcam -B /src/vcam/build -G Ninja -DCMAKE_BUILD_TYPE=Release \
    && cmake --build /src/vcam/build --target vcam -j 4 \
    && cp /src/vcam/build/vcam /tmp/vcam-bin

# Build petabyt/libpict static (TCP only, no libusb backend needed) and our C PTP/IP oracle client.
# libpict-ptpip.patch fixes one-line PTP_IP dispatch omitted in upstream commit 02d12fa.
COPY libpict-ptpip.patch /tmp/libpict-ptpip.patch
RUN curl -fsSL -o /tmp/libpict.tar.gz "https://codeload.github.com/petabyt/libpict/tar.gz/${LIBPICT_COMMIT}" \
    && echo "${LIBPICT_SHA256}  /tmp/libpict.tar.gz" | sha256sum -c - \
    && mkdir -p /src/libpict && tar -xzf /tmp/libpict.tar.gz -C /src/libpict --strip-components=1 \
    && patch -d /src/libpict -p1 --batch < /tmp/libpict-ptpip.patch \
    && cmake -S /src/libpict -B /src/libpict/build -G Ninja \
        -DCMAKE_BUILD_TYPE=Release \
        -DPTP_NO_USB=ON -DPTP_USE_LIBUSB=OFF \
        -DPTP_INCLUDE_BIND=OFF -DPTP_INCLUDE_CLI=OFF -DPTP_INCLUDE_EXAMPLES=OFF \
    && cmake --build /src/libpict/build --target libpict -j 4

COPY pict_client.c /tmp/pict_client.c
RUN cc -O2 -Wall -Wextra -Werror -I/src/libpict/src /tmp/pict_client.c \
        /src/libpict/build/libpict.a -lpthread -lm -o /tmp/pict-client-bin

FROM docker.io/library/python:3.12-slim-bookworm
COPY --from=gobuild /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH
ENV GOPATH=/tmp/gopath GOCACHE=/tmp/gocache CGO_ENABLED=1

ARG AIRNEF_COMMIT=68a051c1ce629bf78f55b511dfbbd4653c49dee0
ARG AIRNEF_SHA256=77409813c419c8a23b972e4c396595dff0bcc091bc9f74c0d18188e745e846a8

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        curl ca-certificates tshark tcpdump gphoto2 gcc libc6-dev libusb-1.0-0 libexif12 libjpeg62-turbo \
    && curl -fsSL -o /tmp/airnef.tar.gz "https://github.com/matlupi/airnef/archive/${AIRNEF_COMMIT}.tar.gz" \
    && echo "${AIRNEF_SHA256}  /tmp/airnef.tar.gz" | sha256sum -c - \
    && mkdir -p /opt/airnef && tar -xzf /tmp/airnef.tar.gz -C /opt/airnef --strip-components=1 \
    && rm -f /tmp/airnef.tar.gz /opt/airnef/six.py \
    && python3 -m pip install --no-cache-dir six==1.17.0 \
    && rm -rf /var/lib/apt/lists/*

COPY --from=gobuild /out/toxiproxy-server /usr/local/bin/toxiproxy-server
COPY --from=cbuild /tmp/vcam-bin /usr/local/bin/vcam
COPY --from=cbuild /tmp/pict-client-bin /usr/local/bin/pict-client

# Smoke-verify oracle binaries can load and report help at image build time.
RUN ldd /usr/local/bin/vcam | grep -q 'not found' && exit 1 || true
RUN vcam 2>&1 | grep -q 'Usage: vcam'
RUN pict-client 2>&1 | grep -q 'usage: pict-client'

WORKDIR /work
