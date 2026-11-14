#!/bin/sh
# Generate the checked-in little-endian CO-RE object used by Linux amd64 and arm64.
# No target kernel headers, Go toolchain, privileges, or target-host compiler needed.
set -eu
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT HUP INT TERM
image=${BPF_BUILD_IMAGE:-debian:trixie-slim}
docker run --rm --network=bridge \
    -v "$root/ebpf:/source/ebpf:ro" -v "$stage:/out" \
    "$image" sh -ec '
        if ! command -v clang >/dev/null 2>&1; then
            apt-get update -qq
            apt-get install -y -qq --no-install-recommends clang llvm
        fi
        clang -target bpfel -mcpu=v3 -O2 -g -Wall -Werror \
            -ffile-prefix-map=/source=. -fdebug-prefix-map=/source=. \
            -I/source/ebpf -c /source/ebpf/lifecycle.bpf.c -o /out/lifecycle_bpfel.o
        llvm-strip -g /out/lifecycle_bpfel.o
    '
mkdir -p "$root/internal/platform/tracing"
cp "$stage/lifecycle_bpfel.o" "$root/internal/platform/tracing/lifecycle_bpfel.o"
printf '%s\n' 'Generated internal/platform/tracing/lifecycle_bpfel.o (CO-RE BTF retained).'
