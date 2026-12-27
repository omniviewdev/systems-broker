#!/usr/bin/env bash
set -euo pipefail

# Use verified upstream binaries, independent of the broker's Go toolchain.
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
version=1.75.0
mode=${1:-}
case "$mode" in
  fmt|fmt-check|lint) ;;
  breaking)
    against=${2:-}
    if [[ -z "$against" ]]; then
      printf 'Usage: bash scripts/proto.sh breaking <buf-input, for example .git#tag=v0.2.0>\n' >&2
      exit 2
    fi ;;
  *) printf 'Usage: bash scripts/proto.sh {fmt|fmt-check|lint|breaking <buf-input>}\n' >&2; exit 2 ;;
esac

os=$(uname -s)
arch=$(uname -m)
case "$os:$arch" in
  Darwin:arm64)
    asset=buf-Darwin-arm64
    digest=f71b009ebd8530b12fd85b060c6c245e15d6e5110ccc8da48d8b6fa71e59330b ;;
  Darwin:x86_64)
    asset=buf-Darwin-x86_64
    digest=ff6d0979143c661d59178a032c57be883b2ac03dc9bf7d00ffca222b0354bd46 ;;
  Linux:aarch64|Linux:arm64)
    asset=buf-Linux-aarch64
    digest=00eb190aa82df17f393e05b04889cc60a0b13b3259d336e21a87d5f23ab4fd26 ;;
  Linux:x86_64)
    asset=buf-Linux-x86_64
    digest=fad1e38d6909bbb583a4da81d8c02a01046e2cd663bde7e337dd24277393764b ;;
  MINGW*:aarch64|MINGW*:arm64|MSYS*:aarch64|MSYS*:arm64)
    asset=buf-Windows-arm64.exe
    digest=57fdfac407c0538707a7d8f7ddc13fcd8770e3c58dcffe7d55e7d8f1804cca61 ;;
  MINGW*:x86_64|MSYS*:x86_64)
    asset=buf-Windows-x86_64.exe
    digest=de35b288e7962ac72aefee5048aff80551a4f0e6ac865a21f838693461ac8b8d ;;
  *) printf 'Unsupported Buf platform: %s %s\n' "$os" "$arch" >&2; exit 1 ;;
esac

verify() {
  local -a checker
  if command -v sha256sum >/dev/null 2>&1; then
    checker=(sha256sum)
  else
    checker=(shasum -a 256)
  fi
  local actual
  actual=$("${checker[@]}" "$1")
  if [[ "${actual%% *}" != "$digest" ]]; then
    printf 'Buf v%s SHA-256 verification failed: %s\n' "$version" "$1" >&2
    return 1
  fi
}

mkdir -p "$root/.tools"
binary="$root/.tools/v$version-$asset"
if [[ ! -f "$binary" ]]; then
  temporary=$(mktemp "$root/.tools/buf-download.XXXXXX")
  trap 'rm -f "$temporary"' EXIT
  curl --fail --location --proto '=https' --tlsv1.2 --max-time 120 \
    "https://github.com/bufbuild/buf/releases/download/v$version/$asset" \
    --output "$temporary"
  verify "$temporary"
  chmod +x "$temporary"
  mv "$temporary" "$binary"
fi
# Check cached files too: a local PATH binary or stale cache cannot change the pin.
verify "$binary"
cd "$root"
case "$mode" in
  fmt) exec "$binary" format -w ;;
  fmt-check) exec "$binary" format --diff --exit-code ;;
  lint) exec "$binary" lint ;;
  breaking) exec "$binary" breaking --against "$against" ;;
esac
