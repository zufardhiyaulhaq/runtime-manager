# Multi-arch: linux/amd64 and linux/arm64. The web and Go stages run on the
# build machine (the UI build is the same for every platform, and Go
# cross-compiles), so no stage needs emulation.
FROM --platform=$BUILDPLATFORM node:24-bookworm-slim AS web

# vite.config.ts writes the build to ../internal/ui/dist.
WORKDIR /src/web
COPY web/package.json web/package-lock.json web/.npmrc ./
RUN npm ci --ignore-scripts
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26.0-bookworm AS builder

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev

WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/ui/dist ./internal/ui/dist
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} \
    go build -trimpath -tags ui -ldflags "-X main.version=${VERSION}" \
    -o /runtime-manager ./cmd/runtime-manager

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /runtime-manager /runtime-manager

EXPOSE 8080 9090
USER 65532:65532
ENTRYPOINT ["/runtime-manager"]
