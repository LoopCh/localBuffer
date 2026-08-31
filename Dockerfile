# Build a fully static binary — the UI is embedded, so the image needs nothing else.
FROM golang:1.26-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/LoopCh/localBuffer/internal/server.Version=${VERSION}" \
      -o /out/localbuffer .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates wget tzdata \
 && adduser -D -u 10001 -h /data buffer \
 && mkdir -p /data && chown buffer:buffer /data

COPY --from=build /out/localbuffer /usr/local/bin/localbuffer

USER buffer
WORKDIR /data
VOLUME /data
EXPOSE 8080

ENV LB_ADDR=:8080 \
    LB_DATA=/data \
    LB_TTL=24h \
    LB_MAX_UPLOAD=1GiB \
    LB_QUOTA=5GiB

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1

ENTRYPOINT ["localbuffer"]
