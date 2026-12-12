# syntax=docker/dockerfile:1

# Build stage: the generated code (sqlc, templ) is committed, so a
# plain go build is all that is needed.
FROM golang:1.27.5-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /feedborne .

# Runtime stage: the binary is static (pure-Go SQLite, no cgo); the
# slim Debian image only adds CA certificates for HTTPS feed fetching
# and tzdata for the TZ environment variable.
FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/*
RUN useradd --system --home-dir /data feedborne \
 && mkdir -p /data \
 && chown feedborne:feedborne /data
COPY --from=build /feedborne /usr/local/bin/feedborne
WORKDIR /data
USER feedborne
EXPOSE 32615
ENTRYPOINT ["feedborne"]
CMD ["serve", "-db", "/data/feedborne.db", "-addr", "0.0.0.0:32615"]
