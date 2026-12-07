FROM golang:1.27.2@sha256:820153096fda4de6ac1b7194d12e416b7dd8f4e9a33d17e0345b111b945162d8 AS builder
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY pkg/ pkg/
COPY api/ api/
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -a -o bff ./cmd/bff
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -a -o flowcollector ./cmd/flowcollector
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -a -o flowforwarder ./cmd/flowforwarder

FROM gcr.io/distroless/static:nonroot@sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329
WORKDIR /
COPY --from=builder /build/bff .
COPY --from=builder /build/flowcollector .
COPY --from=builder /build/flowforwarder .
USER 65532:65532
ENTRYPOINT ["/bff"]
