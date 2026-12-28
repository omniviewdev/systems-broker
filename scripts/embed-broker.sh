#!/usr/bin/env bash
# Builds the broker that a program embeds for pkg/nodebroker: linux/amd64,
# from the source of the exact module version the program's go.mod pins,
# with the exact Go version that module asks for. Run it from the program's
# module root with the directory to fill, as
#
#   go mod download github.com/omniviewdev/systems-broker
#   bash "$(go list -m -f '{{.Dir}}' github.com/omniviewdev/systems-broker)/scripts/embed-broker.sh" pkg/broker/embedded
#
# It writes <dir>/manifest.json and the artifact it names, and leaves a
# .gitkeep there. Nothing is downloaded at run time.
set -euo pipefail

[[ $# -eq 1 && -n "$1" ]] || { echo "usage: embed-broker.sh <directory to fill>" >&2; exit 2; }
out=$1
[[ -d "$out" ]] || { echo "broker: $out is not a directory" >&2; exit 1; }
[[ -f go.mod ]] || { echo "broker: run this from the program's module root" >&2; exit 1; }
export GOWORK=off GOTOOLCHAIN=local GOFLAGS=

module=github.com/omniviewdev/systems-broker

# A replace would build other source than the version the bundle is labelled
# with; the bundle is only ever built from the pinned module.
replaced=$(go list -m -f '{{if .Replace}}{{.Replace.Path}}{{with .Replace.Version}}@{{.}}{{end}}{{end}}' "$module")
if [[ -n "$replaced" ]]; then
  echo "broker: go.mod replaces $module with $replaced; the bundle is built only from the pinned version" >&2
  exit 1
fi
go mod download "$module"
version=$(go list -m -f '{{.Version}}' "$module")
source=$(go list -m -f '{{.Dir}}' "$module")
[[ -n "$version" && -d "$source" ]] || { echo "broker: module $module is not in the module cache" >&2; exit 1; }

# The exact Go version of the broker module, or its toolchain line.
want=$(awk '/^toolchain /{print $2; found=1} END{}' "$source/go.mod")
[[ -n "$want" ]] || want="go$(awk '/^go /{print $2}' "$source/go.mod")"
have=$(go env GOVERSION)
if [[ "$have" != "$want" ]]; then
  echo "broker: $module@$version needs $want; this is $have" >&2
  exit 1
fi

# The wire version the broker speaks, read from its source, becomes the
# manifest's protocol range; pkg/nodebroker refuses a range its client does
# not speak.
wire=$(awk '$1 == "wireVersion" && $2 == "uint32" && $3 == "=" {print $4}' "$source/internal/protocol/protocol.go")
[[ "$wire" =~ ^[0-9]+$ ]] || { echo "broker: cannot read the wire version of $module@$version" >&2; exit 1; }

name="systems-broker_${version}_linux_amd64"
staging=$(mktemp -d)
trap 'rm -rf -- "$staging"' EXIT
# The module cache is read-only and holds the module's own go.mod and go.sum,
# so this builds the pinned source with the broker's dependency versions.
(cd "$source" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOFLAGS=-mod=readonly \
  go build -trimpath -buildvcs=false -ldflags='-s -w' -o "$staging/$name" ./cmd/broker)

sha=$(sha256sum "$staging/$name" | awk '{print $1}')
size=$(wc -c < "$staging/$name" | tr -d '[:space:]')
commit=${version##*-}
time=$(go list -m -f '{{if .Time}}{{.Time.UTC.Format "2006-01-02T15:04:05Z"}}{{end}}' "$module")
cat > "$staging/manifest.json" <<JSON
{"schema_version":1,"artifacts":[{"name":"$name","platform":"linux","arch":"amd64","version":"$version","sha256":"$sha","size":$size,"protocol":{"min":$wire,"max":$wire},"build":{"commit":"$commit","time":"$time","go_version":"$have"}}]}
JSON

find "$out" -mindepth 1 ! -name .gitkeep -delete
mv -- "$staging/$name" "$out/$name"
mv -- "$staging/manifest.json" "$out/manifest.json"
touch "$out/.gitkeep"
printf 'broker: embedded %s (%s bytes, wire %s, %s)\n' "$name" "$size" "$wire" "$have"
