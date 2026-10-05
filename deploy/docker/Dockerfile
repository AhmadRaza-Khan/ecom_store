# Builds one Go binary into a distroless image:
#   docker build -f deploy/docker/Dockerfile --build-arg BIN=api -t ecom-api .
# Note: the worker gains a libvips dependency in module 24 and will then need a
# CGO-enabled build stage and a non-static base image.
ARG GO_VERSION=1.26

FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG BIN
ARG VERSION=dev
ARG COMMIT=unknown
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    test -n "${BIN}" && \
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X github.com/ecom-platform/ecom/internal/platform/buildinfo.Version=${VERSION} -X github.com/ecom-platform/ecom/internal/platform/buildinfo.Commit=${COMMIT}" \
      -o /out/app ./cmd/${BIN}

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]
