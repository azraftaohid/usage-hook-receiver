# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/receiver ./cmd/receiver \
    && mkdir -p /out/data \
    && chown 65532:65532 /out/data \
    && chmod 0755 /out/data

FROM gcr.io/distroless/static-debian12:nonroot

WORKDIR /app

COPY --from=builder /out/receiver /app/receiver
COPY --from=builder --chown=65532:65532 /out/data /data

EXPOSE 8080

USER 65532:65532

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD ["/app/receiver", "-healthcheck"]

ENTRYPOINT ["/app/receiver"]
