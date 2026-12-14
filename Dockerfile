# syntax=docker/dockerfile:1

FROM golang:1.27.5-alpine3.25 AS builder

WORKDIR /app

RUN apk --no-cache add git make build-base coreutils

ENV GOPROXY=direct \
    GOCACHE=/go-cache \
    GOMODCACHE=/gomod-cache \
    CGO_ENABLED=0

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/gomod-cache \
    go mod download

COPY . .
RUN --mount=type=cache,target=/gomod-cache \
    --mount=type=cache,target=/go-cache \
    make build

FROM alpine:3.25 AS runtime

RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -g 1000 -S zkwatch && \
    adduser -u 1000 -S -G zkwatch zkwatch

ENV TZ="UTC"

WORKDIR /app
COPY --from=builder --chown=zkwatch:zkwatch /app/zkwatch /app/zkwatch

USER zkwatch

ENTRYPOINT ["/app/zkwatch"]
CMD ["--conf", "/app/.zkwatch.yaml"]
