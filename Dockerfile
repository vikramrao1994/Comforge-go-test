# syntax=docker/dockerfile:1

# ---- build ----
FROM golang:1.27-alpine AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-trimpath
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -ldflags "-s -w -X github.com/vikramrao1994/hookrelay/internal/app.Version=${VERSION}" -o /out/hookrelay ./cmd/hookrelay && \
    go build -ldflags "-s -w" -o /out/sample-receiver ./cmd/sample-receiver && \
    go build -ldflags "-s -w" -o /out/sample-producer ./cmd/sample-producer

# ---- sample tools (local development only) ----
FROM gcr.io/distroless/static-debian13:nonroot AS samples
COPY --from=build /out/sample-receiver /out/sample-producer /usr/local/bin/
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/sample-receiver"]

# ---- production image ----
# Distroless static: no shell or package manager, runs as uid 65532.
FROM gcr.io/distroless/static-debian13:nonroot AS runtime
COPY --from=build /out/hookrelay /usr/local/bin/hookrelay
USER nonroot:nonroot
EXPOSE 8080
ENV HOOKRELAY_HTTP_ADDR=:8080
HEALTHCHECK --interval=15s --timeout=5s --start-period=20s --retries=3 CMD ["/usr/local/bin/hookrelay", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/hookrelay"]
CMD ["serve"]
