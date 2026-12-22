FROM golang:1.22-alpine AS builder

WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=2.0.0-dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=${VERSION}" -o simulator .

FROM alpine:3.19
RUN addgroup -S -g 10001 simulator && adduser -S -u 10001 -G simulator simulator
WORKDIR /app
COPY --from=builder /app/simulator .
# The web UI is served from disk, so the static assets must ship with the binary
COPY --from=builder /app/web ./web
# fleet.json, OCPI partner profiles and the event log live here; mount a volume
# to keep them. It must be writable by uid 10001.
RUN mkdir -p /app/data && chown simulator:simulator /app/data && chmod 700 /app/data
USER 10001:10001
VOLUME ["/app/data"]
EXPOSE 8080
# The server listens on 127.0.0.1 unless the deployer sets SIM_BIND_ADDR, and
# any other address requires SIM_USER/SIM_PASS or SIM_API_TOKEN.
CMD ["./simulator"]
