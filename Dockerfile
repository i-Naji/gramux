# syntax=docker/dockerfile:1

# Build: docker build --build-arg VERSION=1.0.0 -t gramux .
# Run:   docker run -v gramux:/data -p 127.0.0.1:8787:8787 \
#          -e TELEGRAM_API_ID -e TELEGRAM_API_HASH gramux
# The configuration is /data/config.json: see docs/operations.md, "Running as a service".

ARG GO_VERSION=1.27
FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/i-Naji/gramux/internal/version.Version=${VERSION}" -o /out/gramux ./cmd/gramux \
 && mkdir /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/gramux /gramux
# The one volume: configuration, tokens, database, sessions and files.
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
WORKDIR /data
VOLUME /data
ENV GRAMUX_CONFIG=/data/config.json
EXPOSE 8787
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 CMD ["/gramux", "health"]
ENTRYPOINT ["/gramux"]
CMD ["serve"]
