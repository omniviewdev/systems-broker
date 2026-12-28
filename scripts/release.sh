#!/usr/bin/env bash
set -euo pipefail

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
export GOWORK=off
export GOTOOLCHAIN=local

version=${VERSION:-${1:-}}
if [[ ! "$version" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$ ]]; then
  echo 'Set VERSION or pass a version such as v0.2.0, containing only ASCII letters, digits, dots, underscores, and hyphens.' >&2
  exit 2
fi
for tool in go git jq; do
  command -v "$tool" >/dev/null || { echo "Required release tool missing: $tool" >&2; exit 2; }
done
if command -v sha256sum >/dev/null; then
  digest() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null; then
  digest() { shasum -a 256 "$1" | awk '{print $1}'; }
else
  echo 'Install sha256sum or shasum before building a release.' >&2
  exit 2
fi

# Fixed metadata can be supplied by a reproducible-build environment.
commit=${BUILD_COMMIT:-$(git rev-parse HEAD)}
build_time=${BUILD_TIME:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
go_version=$(go env GOVERSION)
out=${OUT_DIR:-dist}
mkdir -p "$out"
staging=$(mktemp -d "$out/.release.XXXXXXXX")
trap 'rm -rf -- "$staging"' EXIT
entries="$staging/entries.jsonl"
: > "$entries"
: > "$staging/SHA256SUMS"

for platform in linux darwin windows; do
  for arch in amd64 arm64; do
    suffix=
    [[ "$platform" != windows ]] || suffix=.exe
    name="systems-broker_${version}_${platform}_${arch}${suffix}"
    # Failure is fatal. Never replace a missing native implementation with a fake binary.
    CGO_ENABLED=0 GOOS="$platform" GOARCH="$arch" go build \
      -mod=readonly -trimpath -buildvcs=true -ldflags='-s -w' -o "$staging/$name" ./cmd/broker
    sha=$(digest "$staging/$name")
    size=$(wc -c < "$staging/$name" | tr -d '[:space:]')
    jq -cn --arg name "$name" --arg platform "$platform" --arg arch "$arch" \
      --arg version "$version" --arg sha256 "$sha" --argjson size "$size" \
      --arg commit "$commit" --arg time "$build_time" --arg go_version "$go_version" \
      '{name:$name,platform:$platform,arch:$arch,version:$version,sha256:$sha256,size:$size,
        protocol:{min:1,max:1},build:{commit:$commit,time:$time,go_version:$go_version}}' >> "$entries"
    printf '%s  %s\n' "$sha" "$name" >> "$staging/SHA256SUMS"
  done
done
jq -s '{schema_version:1,artifacts:.}' "$entries" > "$staging/manifest.json"
printf '%s  manifest.json\n' "$(digest "$staging/manifest.json")" >> "$staging/SHA256SUMS"

# Keep compliance assets separate from the bootstrap manifest's six-binary contract.
# Missing cached license/source material is fatal before any final outputs change.
OUT_DIR="$staging" VERSION="$version" bash scripts/licenses.sh
license_name="systems-broker_${version}_licenses.tar.gz"
# SHA256SUMS covers every release file, so one signature of it covers them all.
printf '%s  %s\n' "$(digest "$staging/$license_name")" "$license_name" >> "$staging/SHA256SUMS"

# Publish only after all six builds and compliance packaging succeed.
# Only this invocation's named outputs are replaced.
while IFS= read -r name; do
  mv -- "$staging/$name" "$out/$name"
done < <(jq -r '.name' "$entries")
mv -- "$staging/manifest.json" "$out/manifest.json"
mv -- "$staging/SHA256SUMS" "$out/SHA256SUMS"
mv -- "$staging/$license_name" "$out/$license_name"
mv -- "$staging/$license_name.sha256" "$out/$license_name.sha256"
printf 'Built six broker artifacts in %s. Runtime support still requires native acceptance tests.\n' "$out"
