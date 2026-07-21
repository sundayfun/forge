FROM golang:1.26.5-alpine AS builder
WORKDIR /src
ENV GOPROXY=https://goproxy.cn,direct

COPY . .
WORKDIR /src/capi-provider
RUN GOWORK=off go mod download
RUN GOWORK=off CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-capi-provider ./cmd/forge-capi-provider

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/forge-capi-provider /forge-capi-provider
USER 65532:65532
ENTRYPOINT ["/forge-capi-provider"]
