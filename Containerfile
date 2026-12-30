# syntax=docker/dockerfile:1
FROM docker.io/library/golang:1.27.5 AS build

ARG VERSION=dev
WORKDIR /src

COPY go.mod go.sum ./
COPY ptpip/go.mod ./ptpip/go.mod
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/ptpdrop ./cmd/ptpdrop

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/ptpdrop /usr/local/bin/ptpdrop

ENTRYPOINT ["/usr/local/bin/ptpdrop"]
