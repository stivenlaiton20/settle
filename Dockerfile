# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS build
WORKDIR /src

# Dependencies change less often than code. Copying the module files first
# lets the download layer be reused until one of them changes.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build \
      -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/settle ./cmd/settle

# Distroless static: no shell, no package manager, nothing to exploit beyond
# the binary itself, and it runs as an unprivileged user.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/settle /settle
EXPOSE 8080 9090
USER nonroot:nonroot
ENTRYPOINT ["/settle"]
CMD ["serve"]
