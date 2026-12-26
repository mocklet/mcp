# Multi-architecture image published as docker.io/mocklet/mcp (mirrored to
# ghcr.io/mocklet/mcp and registry.gitlab.com/keystr0ke/mocklet-mcp).
# Go cross-compiles for the target platform, so no emulation is needed.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# GOMAXPROCS and GOMEMLIMIT keep the compiler within the CI runner's 2 GB.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOMAXPROCS=1 GOMEMLIMIT=600MiB \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/mocklet-mcp .

FROM gcr.io/distroless/static-debian13:nonroot
# Proves ownership of this image to the official MCP Registry.
LABEL io.modelcontextprotocol.server.name="io.mocklet/mcp"
LABEL org.opencontainers.image.source="https://github.com/mocklet/mcp"
LABEL org.opencontainers.image.description="Mocklet MCP server: create mocks and templates from HAR recordings"
LABEL org.opencontainers.image.licenses="MIT"
COPY --from=build /out/mocklet-mcp /mocklet-mcp
# The remote server (--transport http) listens on 8087.
EXPOSE 8087
ENTRYPOINT ["/mocklet-mcp"]
