#!/usr/bin/env bash
set -euo pipefail
umask 077

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
command -v docker >/dev/null || { printf 'required tool missing: docker\n' >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/systems-broker-systemd.XXXXXXXX")
container=
image=
cleanup() {
    status=$?
    trap - EXIT INT TERM
    if [[ -n "$container" ]]; then
        if [[ "$status" != 0 ]]; then
            printf '\nReal systemd container output (no simulated D-Bus fallback):\n' >&2
            docker logs "$container" >&2 || true
        fi
        if ! docker rm --force "$container" >/dev/null; then
            printf 'failed to remove systemd test container: %s\n' "$container" >&2
            status=1
        fi
    fi
    if [[ -n "$image" ]]; then
        if ! docker image rm "$image" >/dev/null; then
            printf 'failed to remove systemd test image: %s\n' "$image" >&2
            status=1
        fi
    fi
    rm -rf "$work"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Run only against a disposable Linux Docker VM/runner. Docker owns the private
# writable cgroup mount; never bind the host cgroup root or system bus here.
docker build --file "$root/tests/systemd/Dockerfile" --iidfile "$work/image.id" "$root"
image=$(cat "$work/image.id")
container=$(docker create --privileged --cgroupns=private \
    --network none --hostname broker-systemd-live \
    --tmpfs /run --tmpfs /run/lock --tmpfs /tmp \
    --stop-timeout 10 "$image")
docker start "$container" >/dev/null
ready=0
for ((attempt=0; attempt<60; attempt++)); do
    if docker exec "$container" sh -ec 'test -S /run/dbus/system_bus_socket && test -d /run/systemd/system && test -w /sys/fs/cgroup'; then
        ready=1
        break
    fi
    if [[ "$(docker inspect --format '{{.State.Running}}' "$container")" != true ]]; then
        printf 'systemd PID 1 exited; Docker may not provide writable private cgroups\n' >&2
        exit 1
    fi
    sleep 1
done
[[ "$ready" == 1 ]] || { printf 'real systemd/system bus not ready after 60 seconds; privileged private cgroups required\n' >&2; exit 1; }
# The test verifies PID 1, native manager properties and every SDK observation.
docker exec --env BROKER_SYSTEMD_LIVE=1 --env BROKER_TEST_LOCAL_BINARY=/opt/broker \
    --env GOWORK=off --env GOTOOLCHAIN=local \
    "$container" /opt/systemd-live.test -test.v -test.count=1 -test.timeout=3m "$@"
