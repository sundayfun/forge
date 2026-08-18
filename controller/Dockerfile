FROM golang:1.26.6-trixie AS builder
WORKDIR /src
COPY . .
WORKDIR /src/controller
RUN GOWORK=off go mod download
RUN GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-controller ./cmd/forge-controller

FROM gcr.io/distroless/static-debian13:nonroot
LABEL org.opencontainers.image.source="https://github.com/sundayfun/forge"
COPY --from=builder /out/forge-controller /forge-controller
USER 65532:65532
ENTRYPOINT ["/forge-controller"]
