# syntax=docker/dockerfile:1

# Multi-stage build for imap-activesync on Docker Hardened Images (DHI).
#
# Both stages are parameterized so you point them at your DHI org's images and
# `docker login` first. The binary is pure-Go (CGO disabled), so the runtime is
# the minimal DHI "static" (distroless, nonroot) image — no libc, no shell.
#
#   docker build \
#     --build-arg GO_IMAGE=<your-namespace>/dhi-golang:1.26 \
#     --build-arg RUNTIME_IMAGE=<your-namespace>/dhi-static:nonroot \
#     -t imap-activesync .
#
# The defaults below are the public distroless equivalents so the image builds
# out of the box; override both args with your DHI references for production.
ARG GO_IMAGE=golang:1.26
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot

# --- build -----------------------------------------------------------------
FROM ${GO_IMAGE} AS build
WORKDIR /src

# Module graph first, for layer caching. third_party/ holds the replace target
# (a vendored go-imap fork), so it must be present before `go mod download`.
COPY go.mod go.sum ./
COPY third_party/ third_party/
RUN go mod download

COPY . .

# Version stamps mirror the goreleaser ldflags so `imap-activesync version`
# reports something meaningful for image builds too.
ARG VERSION=docker
ARG REVISION=none
ARG BUILD_TIME=unknown
ENV CGO_ENABLED=0 GOOS=linux GOFLAGS=-trimpath
RUN go build \
      -ldflags="-s -w \
        -X imap-activesync/internal/version.Version=${VERSION} \
        -X imap-activesync/internal/version.Revision=${REVISION} \
        -X imap-activesync/internal/version.BuildTime=${BUILD_TIME}" \
      -o /out/imap-activesync ./cmd/imap-activesync

# Stage an empty data dir so a fresh named volume mounted at /data inherits the
# runtime's nonroot ownership (Docker seeds an empty volume from the image path,
# ownership included — otherwise the nonroot process can't write the bbolt DB).
RUN mkdir -p /data

# --- runtime ---------------------------------------------------------------
FROM ${RUNTIME_IMAGE}

# distroless/DHI "static" nonroot runs as uid 65532.
ARG UID=65532
COPY --from=build /out/imap-activesync /app/imap-activesync
COPY --from=build --chown=${UID}:${UID} /data /data

# Configuration is supplied entirely via env (IMAP_ACTIVESYNC_*); no file needed.
# Bind on all interfaces (the container is fronted by a reverse proxy / compose
# network) and keep the bbolt DB on the /data volume.
ENV IMAP_ACTIVESYNC_LISTEN=0.0.0.0:9000 \
    IMAP_ACTIVESYNC_DATA_DIR=/data/eas.db

VOLUME /data
EXPOSE 9000

ENTRYPOINT ["/app/imap-activesync"]
