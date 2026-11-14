#!/usr/bin/env bash
set -euo pipefail
umask 077

if [[ $# != 1 ]]; then
    printf 'usage: %s NEW_UPLOAD_RESULT.ndjson\n' "$0" >&2
    exit 2
fi
result=$1
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
command -v go >/dev/null || { printf 'required tool missing: go\n' >&2; exit 1; }
actual=$(GOWORK=off GOTOOLCHAIN=local go env GOVERSION)
[[ "$actual" == go1.27.4 ]] || { printf 'need Go 1.27.4; actual %s\n' "$actual" >&2; exit 1; }
(set -o noclobber; : > "$result") || { printf 'result file already exists: %s\n' "$result" >&2; exit 1; }
result=$(cd "$(dirname "$result")" && pwd)/$(basename "$result")
work=$(mktemp -d "${TMPDIR:-/tmp}/systems-broker-ssh-upload.XXXXXXXX")
cleanup() {
    status=$?
    trap - EXIT
    if ! rm -rf "$work"; then
        printf 'cleanup failed for upload controller temporary directory: %s\n' "$work" >&2
        status=1
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$root"
GOWORK=off GOTOOLCHAIN=local go build -mod=readonly -trimpath -o "$work/upload" ./tests/benchmarks/ssh >&2
"$work/upload" | tee "$result"
