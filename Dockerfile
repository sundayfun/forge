FROM golang:1.26.5-alpine AS builder
WORKDIR /src
ENV GOPROXY=https://goproxy.cn,direct

COPY go.work ./
COPY api/go.mod api/go.sum ./api/
COPY apiserver/go.mod apiserver/go.sum ./apiserver/
COPY capi-provider/go.mod capi-provider/go.sum ./capi-provider/
COPY cli/go.mod cli/go.sum ./cli/
COPY controller/go.mod controller/go.sum ./controller/
COPY host-agent/go.mod host-agent/go.sum ./host-agent/
COPY host-provider/go.mod host-provider/go.sum ./host-provider/
COPY runtime-sim/go.mod ./runtime-sim/
RUN go work sync

COPY api ./api
COPY apiserver ./apiserver
COPY capi-provider ./capi-provider
COPY cli ./cli
COPY controller ./controller
COPY host-agent ./host-agent
COPY host-provider ./host-provider
COPY runtime-sim ./runtime-sim

RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-controller ./controller/cmd/forge-controller && \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-apiserver ./apiserver/cmd/forge-apiserver && \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-capi-provider ./capi-provider/cmd/forge-capi-provider && \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-host-provider ./host-provider/cmd/forge-host-provider && \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-host-agent ./host-agent/cmd/forge-host-agent && \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-host-helper ./host-agent/cmd/forge-host-helper && \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge ./cli/cmd/forge && \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/forge-runtime-sim ./runtime-sim/cmd/forge-runtime-sim

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/forge-controller /forge-controller
COPY --from=builder /out/forge-apiserver /forge-apiserver
COPY --from=builder /out/forge-capi-provider /forge-capi-provider
COPY --from=builder /out/forge-host-provider /forge-host-provider
COPY --from=builder /out/forge-host-agent /forge-host-agent
COPY --from=builder /out/forge-host-helper /forge-host-helper
COPY --from=builder /out/forge /forge
COPY --from=builder /out/forge-runtime-sim /forge-runtime-sim
USER 65532:65532
ENTRYPOINT ["/forge-controller"]
