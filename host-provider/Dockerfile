FROM golang:1.26.5-trixie AS builder
WORKDIR /src
COPY . .
WORKDIR /src/host-provider
RUN GOWORK=off go mod download
RUN GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-host-provider ./cmd/forge-host-provider

FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.source="https://github.com/sundayfun/forge"
COPY --from=builder /out/forge-host-provider /forge-host-provider
USER 65532:65532
ENTRYPOINT ["/forge-host-provider"]
