FROM golang:1.26.5-trixie AS builder
WORKDIR /src
COPY . .
WORKDIR /src/capi-provider
RUN GOWORK=off go mod download
RUN GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-capi-provider ./cmd/forge-capi-provider

FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.source="https://github.com/sundayfun/forge"
COPY --from=builder /out/forge-capi-provider /forge-capi-provider
USER 65532:65532
ENTRYPOINT ["/forge-capi-provider"]
