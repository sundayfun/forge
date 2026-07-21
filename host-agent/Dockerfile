FROM golang:1.26.5-alpine AS builder
WORKDIR /src
ENV GOPROXY=https://goproxy.cn,direct

COPY . .
WORKDIR /src/host-agent
RUN GOWORK=off go mod download
RUN GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-host-agent ./cmd/forge-host-agent && \
    GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-host-helper ./cmd/forge-host-helper

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/forge-host-agent /forge-host-agent
COPY --from=builder /out/forge-host-helper /usr/local/libexec/forge-host-helper
ENV FORGE_HOST_HELPER=/usr/local/libexec/forge-host-helper
USER 65532:65532
ENTRYPOINT ["/forge-host-agent"]
