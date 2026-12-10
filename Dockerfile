# Builds both images from one Dockerfile:
#   docker build --target manager   -t hassfleet .
#   docker build --target connector -t hassfleet-connector .
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/hassfleet ./cmd/manager \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/hassfleet-connector ./cmd/connector

FROM alpine:3.22 AS base
RUN apk add --no-cache ca-certificates tzdata

FROM base AS connector
COPY --from=build /out/hassfleet-connector /usr/local/bin/hassfleet-connector
VOLUME /data
ENTRYPOINT ["/usr/local/bin/hassfleet-connector"]

FROM base AS manager
COPY --from=build /out/hassfleet /usr/local/bin/hassfleet
VOLUME /data
EXPOSE 8080 7443
ENTRYPOINT ["/usr/local/bin/hassfleet"]
