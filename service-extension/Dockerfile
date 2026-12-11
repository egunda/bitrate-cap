# Multi-stage Dockerfile to compile the Go Proxy-Wasm plugin as a WASI reactor
# using upstream Go 1.24+ (required by github.com/proxy-wasm/proxy-wasm-go-sdk)
# and package it into a minimal scratch OCI image for Google Cloud Service Extensions.
FROM golang:1.24 AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY main.go ./
RUN GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o /plugin.wasm main.go

FROM scratch
COPY --from=builder /plugin.wasm /plugin.wasm
