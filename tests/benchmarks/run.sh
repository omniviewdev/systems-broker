#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 1 ]]; then
    printf 'usage: %s NEW_RESULT_FILE [go test flags]\n' "$0" >&2
    exit 2
fi
result=$1
shift
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
# Never overwrite a prior measurement. Results are evidence, not fixtures.
(set -o noclobber; : > "$result") || { printf 'result file already exists: %s\n' "$result" >&2; exit 1; }
result=$(cd "$(dirname "$result")" && pwd)/$(basename "$result")
cd "$root"
{
    printf 'Systems broker deterministic protobuf and SDK-state benchmarks\n'
    printf 'UTC: %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')"
    printf 'Kernel: '
    uname -a
    GOWORK=off go version
    GOWORK=off go env -json GOOS GOARCH GOHOSTOS GOHOSTARCH
    printf 'Workload: process tables 100/1000/10000; delta updates 1/10/100 percent; typed CPUs 8/64/256\n'
    printf 'Default: 5 samples, benchmem; go test metadata includes CPU model and benchmark worker count\n\n'
    GOWORK=off go test -run '^$' -bench . -benchmem -count=5 "$@" ./tests/benchmarks
} 2>&1 | tee "$result"
