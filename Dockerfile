# syntax=docker/dockerfile:1

FROM golang:1.24-alpine AS builder
WORKDIR /src

COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
COPY web ./web

ARG TARGETOS=linux
ARG TARGETARCH=amd64

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/dumbdrop ./cmd/dumbdrop

FROM gcr.io/distroless/static-debian12:latest
WORKDIR /app

COPY --from=builder /out/dumbdrop /dumbdrop

ENV PORT=3000 \
    UPLOAD_DIR=/app/uploads

EXPOSE 3000

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD ["/dumbdrop", "--healthcheck"]

ENTRYPOINT ["/dumbdrop"]
