# Builds one Go binary:
#   static (api, migrate, sooqunactl):    distroless, no libc
#     docker build -f deploy/docker/Dockerfile --target static --build-arg BIN=api -t sooquna-api .
#   vips (storefront, worker):         cgo + libvips (image pipeline), ffmpeg for video posters
#     docker build -f deploy/docker/Dockerfile --target vips --build-arg BIN=worker -t sooquna-worker .
ARG GO_VERSION=1.26.10

FROM golang:${GO_VERSION}-bookworm AS build
RUN apt-get update && apt-get install -y --no-install-recommends libvips-dev && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG BIN
ARG VERSION=dev
ARG COMMIT=unknown
ARG CGO=0
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    test -n "${BIN}" && \
    CGO_ENABLED=${CGO} go build -trimpath \
      -ldflags "-s -w -X github.com/sooquna/sooquna/internal/platform/buildinfo.Version=${VERSION} -X github.com/sooquna/sooquna/internal/platform/buildinfo.Commit=${COMMIT}" \
      -o /out/app ./cmd/${BIN}

FROM gcr.io/distroless/static-debian12:nonroot AS static
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]

FROM debian:bookworm-slim AS vips
RUN apt-get update && apt-get install -y --no-install-recommends libvips42 ffmpeg ca-certificates \
    && rm -rf /var/lib/apt/lists/* && useradd --system --uid 65532 --no-create-home nonroot
COPY --from=build /out/app /app
USER 65532:65532
ENTRYPOINT ["/app"]
