#!/usr/bin/env bash
set -euo pipefail
umask 077

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
for tool in docker go ssh ssh-keygen shasum; do
    command -v "$tool" >/dev/null || { printf 'required tool missing: %s\n' "$tool" >&2; exit 1; }
done
case "${BROKER_TEST_SYSTEMD:-0}" in 0|1) ;; *) printf 'BROKER_TEST_SYSTEMD must be 0 or 1\n' >&2; exit 1 ;; esac
delay_ms=${BROKER_TEST_SSH_DELAY_MS:-0}
if [[ ! "$delay_ms" =~ ^(0|[1-9][0-9]{0,2})$ ]] || ((delay_ms > 250)); then
    printf 'BROKER_TEST_SSH_DELAY_MS must be an integer from 0 to 250\n' >&2
    exit 1
fi
bench_result=${BROKER_TEST_BENCH_RESULT:-}
if [[ -n "$bench_result" ]]; then
    bench_result=$(cd "$(dirname "$bench_result")" && pwd)/$(basename "$bench_result")
    for result in "$bench_result" "$bench_result.upload.ndjson"; do
        [[ ! -e "$result" && ! -L "$result" ]] || { printf 'benchmark result already exists: %s\n' "$result" >&2; exit 1; }
    done
fi
work=$(mktemp -d "${TMPDIR:-/tmp}/systems-broker-integration.XXXXXXXX")
container=
image=
image_tag="systems-broker-integration:$(basename "$work" | tr '[:upper:]' '[:lower:]')"
cleanup() {
    status=$?
    trap - EXIT
    if [[ -n "$container" ]]; then
        if [[ $status != 0 ]]; then docker logs "$container" >&2 || true; fi
        if ! docker rm -f "$container" >/dev/null; then
            printf 'cleanup failed for owned integration container: %s\n' "$container" >&2
            status=1
        fi
    fi
    if [[ -n "$image" ]]; then
        if ! docker image rm "$image_tag" >/dev/null; then
            printf 'cleanup failed for owned integration image tag: %s\n' "$image_tag" >&2
            status=1
        fi
    fi
    if ! rm -rf "$work"; then
        printf 'cleanup failed for integration temporary directory: %s\n' "$work" >&2
        status=1
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

ssh-keygen -q -t ed25519 -N '' -C systems-broker-integration -f "$work/id_ed25519"
docker build --tag "$image_tag" --iidfile "$work/image.id" "$root/tests/integration"
image=$(cat "$work/image.id")
arch=$(docker image inspect --format '{{.Architecture}}' "$image")
case "$arch" in amd64|arm64) ;; *) printf 'unsupported Docker architecture: %s\n' "$arch" >&2; exit 1 ;; esac
mkdir "$work/artifacts"
artifact="broker-linux-$arch"
(
    cd "$root"
    GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$work/artifacts/$artifact" ./cmd/broker
    GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$work/workload" ./tests/integration/workload
    GOWORK=off GOOS="$(go env GOHOSTOS)" GOARCH="$(go env GOHOSTARCH)" go build -trimpath -o "$work/local-broker" ./cmd/broker
)
chmod 0755 "$work/artifacts/$artifact" "$work/workload" "$work/local-broker"
sha=$(shasum -a 256 "$work/artifacts/$artifact")
sha=${sha%% *}
size=$(wc -c < "$work/artifacts/$artifact" | tr -d '[:space:]')
printf '{"schema_version":1,"artifacts":[{"name":"%s","platform":"linux","arch":"%s","version":"integration","sha256":"%s","size":%s,"protocol":{"min":1,"max":1},"build":{"commit":"integration-local","time":"","go_version":""}}]}\n' \
    "$artifact" "$arch" "$sha" "$size" > "$work/manifest.json"

args=(--hostname broker-integration --publish 127.0.0.1::22 --pids-limit 2048 --memory 768m --cpus 2 --ulimit nofile=8192:8192)
if [[ "${BROKER_TEST_SYSTEMD:-0}" == 1 ]]; then
    # Explicit opt-in only. Use a disposable Docker host: this grants the test
    # container broad kernel access and a writable host cgroup mount.
    args+=(--privileged --cgroupns=host --volume /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock --stop-signal SIGRTMIN+3 --env BROKER_TEST_SYSTEMD=1)
else
    args+=(--security-opt no-new-privileges)
fi
if ((delay_ms > 0)); then
    args+=(--cap-add NET_ADMIN)
fi
container=$(docker create "${args[@]}" "$image")
docker cp "$work/id_ed25519.pub" "$container:/etc/broker-test-key.pub"
docker cp "$work/artifacts/$artifact" "$container:/home/broker-test/broker"
docker cp "$work/workload" "$container:/home/broker-test/workload"
docker start "$container" >/dev/null
address=$(docker port "$container" 22/tcp)
port=${address##*:}
[[ "$port" =~ ^[0-9]+$ ]] || { printf 'invalid Docker SSH port: %s\n' "$address" >&2; exit 1; }

# Pin the key through the already-trusted local Docker control plane. Do not
# trust ssh-keyscan output from an unauthenticated network connection.
ready=0
for ((attempt=0; attempt<60; attempt++)); do
    if docker cp "$container:/etc/ssh/ssh_host_ed25519_key.pub" "$work/host.pub" >/dev/null 2>&1; then
        printf '[127.0.0.1]:%s %s\n' "$port" "$(cat "$work/host.pub")" > "$work/known_hosts"
        if ssh -F /dev/null -p "$port" -i "$work/id_ed25519" -o IdentitiesOnly=yes -o BatchMode=yes \
            -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$work/known_hosts" -o GlobalKnownHostsFile=/dev/null \
            -o ConnectTimeout=1 broker-test@127.0.0.1 true >/dev/null 2>&1; then
            ready=1
            break
        fi
    fi
    if [[ $(docker inspect --format '{{.State.Running}}' "$container") != true ]]; then break; fi
    sleep 1
done
[[ "$ready" == 1 ]] || { printf 'SSH target failed readiness within 60 seconds\n' >&2; exit 1; }
if [[ "${BROKER_TEST_SYSTEMD:-0}" == 1 ]]; then
    docker exec "$container" systemctl is-active --quiet ssh.service
fi
if ((delay_ms > 0)); then
    # This private Docker network interface belongs only to this invocation.
    # Delay server egress only; this is not a configured or measured RTT.
    docker exec "$container" tc qdisc add dev eth0 root netem delay "${delay_ms}ms"
fi

export BROKER_INTEGRATION=1
export BROKER_TEST_SSH_ADDR="127.0.0.1:$port"
export BROKER_TEST_SSH_USER=broker-test
export BROKER_TEST_SSH_KEY="$work/id_ed25519"
export BROKER_TEST_KNOWN_HOSTS="$work/known_hosts"
export BROKER_TEST_REMOTE_BINARY=/home/broker-test/broker
export BROKER_TEST_REMOTE_WORKLOAD=/home/broker-test/workload
export BROKER_TEST_LOCAL_BINARY="$work/local-broker"
export BROKER_TEST_ARTIFACTS="$work/artifacts"
export BROKER_TEST_MANIFEST="$work/manifest.json"
export BROKER_TEST_SYSTEMD="${BROKER_TEST_SYSTEMD:-0}"
export BROKER_TEST_SSH_DELAY_MS="$delay_ms"
export BROKER_TEST_SSH_IMAGE_ID="$image"
cd "$root"
# Pass extra go test flags directly, for example -race, -count=3 or -run TestSSHProcessSpawnReap.
GOWORK=off go test -tags=integration -timeout=10m -count=1 "$@" ./tests/integration
if [[ -n "$bench_result" ]]; then
    bash tests/benchmarks/ssh/run.sh "$bench_result.upload.ndjson"
    bash tests/benchmarks/live.sh "$bench_result" --ssh \
        --samples 1 --idle 15s --observe 15s --timeout 5m \
        --container-image-id "$image" \
        --hardware-label "${BROKER_TEST_BENCH_HARDWARE_LABEL:-unknown}" \
        --virtualization-label "${BROKER_TEST_BENCH_VIRTUALIZATION_LABEL:-Docker SSH fixture; underlying hardware/VM unknown}"
fi
