# syntax=docker/dockerfile:1
# Works with both `docker build` and `podman build` (buildah supports cache mounts).

ARG GO_VERSION=1.27

FROM docker.io/library/golang:${GO_VERSION}-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-trimpath

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -ldflags="-s -w -X main.version=${VERSION}" -o /out/tordex ./cmd/tordex

# Static, shell-less, runs as uid 65532.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/tordex /tordex
USER nonroot:nonroot
EXPOSE 7000/tcp 6881/udp
ENTRYPOINT ["/tordex"]
CMD ["serve"]
