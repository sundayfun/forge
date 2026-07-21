FROM golang:1.26.5-alpine AS builder
WORKDIR /src
ENV GOPROXY=https://goproxy.cn,direct

COPY . .
WORKDIR /src/test/runtime-sim
RUN GOWORK=off go mod download
RUN GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-runtime-sim ./cmd/forge-runtime-sim

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/forge-runtime-sim /forge-runtime-sim
USER 65532:65532
ENTRYPOINT ["/forge-runtime-sim"]
