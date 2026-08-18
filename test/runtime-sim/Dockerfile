FROM golang:1.26.6-trixie AS builder
WORKDIR /src
COPY . .
WORKDIR /src/test/runtime-sim
RUN GOWORK=off go mod download
RUN GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-runtime-sim ./cmd/forge-runtime-sim

FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.source="https://github.com/sundayfun/forge"
COPY --from=builder /out/forge-runtime-sim /forge-runtime-sim
USER 65532:65532
ENTRYPOINT ["/forge-runtime-sim"]
