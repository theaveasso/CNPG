# One Dockerfile for every service: docker build --build-arg SERVICE=wallet .
FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY . .
ARG SERVICE
ARG VERSION=dev
# The caches outlive the layer, so only new modules are downloaded and only changed packages compiled.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /service ./cmd/${SERVICE}

# No shell and no package manager. debian13:nonroot, pinned so a build is repeatable.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /service /service
# A number, not a name: Kubernetes can only check that a number isn't root.
USER 65532:65532
ENTRYPOINT ["/service"]
HEALTHCHECK --interval=10s --timeout=4s --start-period=30s --start-interval=1s CMD ["/service", "-healthcheck"]
