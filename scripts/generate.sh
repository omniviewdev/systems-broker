#!/usr/bin/env bash
set -euo pipefail

# Run with bash scripts/generate.sh. No host protoc or Go generator is used.
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
# Canonicalize and validate handwritten schemas before generating Go bindings.
bash "$root/scripts/proto.sh" fmt
bash "$root/scripts/proto.sh" lint
image=systems-broker-protobuf:33.0-go1.36.11-toolchain1.27.4

docker build --tag "$image" - <<'DOCKERFILE'
FROM golang:1.27.4-bookworm
ARG TARGETARCH
ENV GOWORK=off GOTOOLCHAIN=local
RUN apt-get update && apt-get install -y --no-install-recommends unzip ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) platform=x86_64; digest=d99c011b799e9e412064244f0be417e5d76c9b6ace13a2ac735330fa7d57ad8f ;; \
      arm64) platform=aarch_64; digest=4b96bc91f8b54d829b8c3ca2207ff1ceb774843321e4fa5a68502faece584272 ;; \
      *) echo "unsupported generator architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl --fail --location --proto '=https' --tlsv1.2 --max-time 120 \
      "https://github.com/protocolbuffers/protobuf/releases/download/v33.0/protoc-33.0-linux-${platform}.zip" \
      --output /tmp/protoc.zip; \
    printf '%s  /tmp/protoc.zip\n' "$digest" | sha256sum --check --strict; \
    unzip /tmp/protoc.zip 'bin/protoc' 'include/*' -d /opt/protobuf; \
    rm /tmp/protoc.zip
RUN GOBIN=/usr/local/bin go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.11
ENV PATH=/opt/protobuf/bin:/usr/local/bin:/usr/local/go/bin:/usr/bin:/bin
WORKDIR /src
ENTRYPOINT ["protoc"]
DOCKERFILE

# Generation needs no network and writes files as the invoking user on Linux.
docker run --rm --network=none --user "$(id -u):$(id -g)" \
  --mount "type=bind,source=$root,target=/src" "$image" \
  --proto_path=. --proto_path=api/proto \
  --go_out=. --go_opt=module=github.com/omniviewdev/systems-broker \
  api/proto/broker/v1/broker.proto broker/v1/drive_topology.proto broker/v1/filesystem.proto \
  broker/v1/filesystem_observe.proto broker/v1/node_health.proto broker/v1/package_management.proto \
  broker/v1/packages.proto broker/v1/service_control.proto broker/v1/service_units.proto \
  broker/policy/v1alpha1/policy.proto broker/policy/v1alpha1/fixture.proto
