#!/usr/bin/env bash
set -euo pipefail
umask 077

if [[ $# -lt 1 ]]; then
    printf 'usage: %s NEW_RESULT.ndjson [--local|--docker|--ssh] [live flags]\n' "$0" >&2
    exit 2
fi
result=$1
shift
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
mode=
args=()
for arg in "$@"; do
    case "$arg" in
        --local|--docker|--ssh)
            [[ -z "$mode" ]] || { printf 'choose only one execution mode\n' >&2; exit 2; }
            mode=${arg#--}
            ;;
        *) args+=("$arg") ;;
    esac
done
if [[ -z "$mode" ]]; then
    if [[ -n "${BROKER_TEST_SSH_ADDR:-}" ]]; then mode=ssh; else mode=local; fi
fi
# Evidence is append-never and private. Build logs stay on stderr, not in NDJSON.
(set -o noclobber; : > "$result") || { printf 'result file already exists: %s\n' "$result" >&2; exit 1; }
result=$(cd "$(dirname "$result")" && pwd)/$(basename "$result")
work=$(mktemp -d "${TMPDIR:-/tmp}/systems-broker-live.XXXXXXXX")
container=
image_tag=
cleanup() {
    status=$?
    trap - EXIT
    if [[ -n "$container" ]]; then
        if ! docker rm -f "$container" >/dev/null; then
            printf 'cleanup failed for owned live container: %s\n' "$container" >&2
            status=1
        fi
    fi
    if [[ -n "$image_tag" ]]; then
        # Remove only this invocation's tag, never an image ID shared by others.
        if ! docker image rm "$image_tag" >/dev/null; then
            printf 'cleanup failed for owned live image tag: %s\n' "$image_tag" >&2
            status=1
        fi
    fi
    if ! rm -rf "$work"; then
        printf 'cleanup failed for live temporary directory: %s\n' "$work" >&2
        status=1
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$root"

if [[ "$mode" == docker ]]; then
    command -v docker >/dev/null || { printf 'required tool missing: docker\n' >&2; exit 1; }
    image_tag="systems-broker-live:$(basename "$work" | tr '[:upper:]' '[:lower:]')"
    docker build --tag "$image_tag" --iidfile "$work/image.id" --file tests/benchmarks/live/Dockerfile . >&2
    image=$(cat "$work/image.id")
    # Assign a real, private OS machine identity to this ephemeral container.
    # Minimal Debian images intentionally omit machine-id; the broker must not invent one.
    docker run --rm --network none --read-only --cap-drop ALL --entrypoint /bin/sh "$image" \
        -c 'tr -d "[:space:]-" < /proc/sys/kernel/random/uuid' > "$work/machine-id"
    chmod 0444 "$work/machine-id"
    # One private PID/network namespace. No SSH daemon, published ports,
    # privileges, host PID namespace, or repository mount enters the workload.
    container=$(docker create --init --network none --read-only \
        --cap-drop ALL --security-opt no-new-privileges --user 65534:65534 \
        --pids-limit 1152 --memory 1g --memory-swap 1g --cpus 2 \
        --ulimit nofile=8192:8192 --stop-timeout 5 \
        --tmpfs /tmp:rw,noexec,nosuid,nodev,size=32m,mode=1777 \
        --mount "type=bind,src=$work/machine-id,dst=/etc/machine-id,readonly" \
        --env BROKER_LIVE_FIXTURE=1 "$image" \
        --broker /usr/local/bin/broker --transport local --execution-environment docker \
        --container-image-id "$image" --processes 100 --socket-pairs 512 "${args[@]}")
    docker start --attach "$container" | tee "$result"
    exit_code=$(docker inspect --format '{{.State.ExitCode}}' "$container")
    [[ "$exit_code" == 0 ]] || { printf 'live container exited %s; inspect NDJSON run_end\n' "$exit_code" >&2; exit 1; }
else
    command -v go >/dev/null || { printf 'required tool missing: go\n' >&2; exit 1; }
    actual=$(GOWORK=off GOTOOLCHAIN=local go env GOVERSION)
    [[ "$actual" == go1.27.4 ]] || { printf 'need Go 1.27.4; actual %s\n' "$actual" >&2; exit 1; }
    GOWORK=off GOTOOLCHAIN=local go build -mod=readonly -trimpath -o "$work/live" ./tests/benchmarks/live >&2
    if [[ "$mode" == local ]]; then
        GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0 go build -mod=readonly -trimpath -o "$work/broker" ./cmd/broker >&2
        "$work/live" --broker "$work/broker" --transport local --execution-environment native "${args[@]}" | tee "$result"
    else
        # Reuse BROKER_TEST_* credentials, pinned host keys and verified artifacts
        # from the real integration harness. Never construct another SSH server.
        "$work/live" --transport ssh --execution-environment ssh "${args[@]}" | tee "$result"
    fi
fi
