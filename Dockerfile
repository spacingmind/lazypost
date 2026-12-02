# Build a fully static binary; no CGO, no shell in the final image.
FROM golang:1.26 AS builder

ARG VERSION=dev

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/lazypost ./cmd/lazypost

# Distroless has no shell and no chown: create the data directory here and
# transfer its ownership with COPY --chown below. The placeholder guarantees
# the destination directory exists even when the source directory is empty.
RUN mkdir -p /data && touch /data/.keep

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/lazypost /lazypost
COPY --from=builder --chown=65532:65532 /data /data

ENV LAZYPOST_DATA_DIR=/data LAZYPOST_LISTEN=:8080
VOLUME /data
EXPOSE 8080
USER nonroot

# The healthcheck subcommand issues an HTTP GET to http://127.0.0.1:8080/healthz
# and exits 0 when healthy, 1 otherwise (see README "CLI reference").
HEALTHCHECK CMD ["/lazypost", "healthcheck"]

ENTRYPOINT ["/lazypost"]
CMD ["serve"]
