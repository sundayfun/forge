FROM golang:1.26.6-trixie AS builder
WORKDIR /src
COPY . .
WORKDIR /src/host-agent
RUN GOWORK=off go mod download
RUN GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-host-agent ./cmd/forge-host-agent && \
    GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-host-helper ./cmd/forge-host-helper

FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.source="https://github.com/sundayfun/forge"
COPY --from=builder /out/forge-host-agent /forge-host-agent
COPY --from=builder /out/forge-host-helper /usr/local/libexec/forge-host-helper
ENV FORGE_HOST_HELPER=/usr/local/libexec/forge-host-helper
USER 65532:65532
ENTRYPOINT ["/forge-host-agent"]
