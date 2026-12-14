FROM golang:1.27.5-alpine3.25 AS base

WORKDIR /app

RUN apk --no-cache add git make build-base coreutils
ENV GOPROXY=direct

COPY go.mod go.sum ./

ENV GOCACHE=/go-cache
ENV GOMODCACHE=/gomod-cache 

COPY . .

RUN --mount=type=cache,target=/gomod-cache --mount=type=cache,target=/go-cache \
	go build -o zkwatch .

FROM alpine:3.25 AS runtime
WORKDIR /app
RUN apk add --no-cache tzdata 
ENV TZ="UTC"
COPY --from=base /app/zkwatch /app/zkwatch
ENTRYPOINT [ "/app/zkwatch" ]
CMD [ "--conf", "/app/.zkwatch.yaml" ]
