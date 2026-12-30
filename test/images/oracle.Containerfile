# syntax=docker/dockerfile:1
# Cross-oracle test image: Go toolchain + Python + pinned matlupi/airnef + Toxiproxy + tshark/tcpdump.
FROM docker.io/library/golang:1.27.5 AS gobuild
RUN GOBIN=/out CGO_ENABLED=0 go install github.com/Shopify/toxiproxy/v2/cmd/server@v2.13.0 \
    && mv /out/server /out/toxiproxy-server

FROM docker.io/library/python:3.12-slim-bookworm
COPY --from=gobuild /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH
ENV GOPATH=/tmp/gopath GOCACHE=/tmp/gocache CGO_ENABLED=1

ARG AIRNEF_COMMIT=68a051c1ce629bf78f55b511dfbbd4653c49dee0
ARG AIRNEF_SHA256=77409813c419c8a23b972e4c396595dff0bcc091bc9f74c0d18188e745e846a8

RUN apt-get update && apt-get install -y --no-install-recommends curl ca-certificates tshark tcpdump \
    && curl -fsSL -o /tmp/airnef.tar.gz "https://github.com/matlupi/airnef/archive/${AIRNEF_COMMIT}.tar.gz" \
    && echo "${AIRNEF_SHA256}  /tmp/airnef.tar.gz" | sha256sum -c - \
    && mkdir -p /opt/airnef && tar -xzf /tmp/airnef.tar.gz -C /opt/airnef --strip-components=1 \
    && rm -f /tmp/airnef.tar.gz /opt/airnef/six.py \
    && python3 -m pip install --no-cache-dir six==1.17.0 \
    && rm -rf /var/lib/apt/lists/*

COPY --from=gobuild /out/toxiproxy-server /usr/local/bin/toxiproxy-server
WORKDIR /work
