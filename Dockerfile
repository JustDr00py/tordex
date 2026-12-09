# syntax=docker/dockerfile:1
# Works with both `docker build` and `podman build` (buildah supports cache mounts).

ARG GO_VERSION=1.27

# The build stage runs on the build host and cross-compiles (pure Go,
# CGO off), so multi-arch images need no emulation: the final stage only
# copies files.
FROM --platform=$BUILDPLATFORM docker.io/library/golang:${GO_VERSION}-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-trimpath

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
ARG VERSION=dev
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -ldflags="-s -w -X main.version=${VERSION}" -o /out/tordex ./cmd/tordex

# Static, shell-less, runs as uid 65532.
FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.source="https://github.com/JustDr00py/tordex" \
      org.opencontainers.image.description="Self-hosted Stremio torrent indexer and stream addon"
COPY --from=build /out/tordex /tordex
USER nonroot:nonroot
EXPOSE 7000/tcp 6881/udp
ENTRYPOINT ["/tordex"]
CMD ["serve"]
