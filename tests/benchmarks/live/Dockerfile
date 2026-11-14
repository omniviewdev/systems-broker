FROM golang:1.27.4-bookworm AS build
ENV GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api ./api
COPY internal ./internal
COPY pkg ./pkg
COPY cmd/broker ./cmd/broker
COPY tests/benchmarks/live ./tests/benchmarks/live
RUN go build -mod=readonly -trimpath -o /out/broker ./cmd/broker \
    && go build -mod=readonly -trimpath -o /out/live ./tests/benchmarks/live

FROM debian:bookworm-slim
COPY --from=build /out/broker /out/live /usr/local/bin/
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/live"]
