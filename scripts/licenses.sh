#!/usr/bin/env bash
# Package retained license texts and BPF sources without fetching license files.
set -euo pipefail
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
version=${VERSION:-${1:-}}
if [[ ! "$version" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$ ]]; then
  echo 'Set VERSION or pass a safe release version.' >&2
  exit 2
fi
out=${OUT_DIR:-dist}
mkdir -p "$out"
stage=$(mktemp -d "$out/.licenses.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
# Read the exact requirements, including indirect and non-release-platform modules.
go mod edit -json > "$stage/go-mod.json"
modules=()
while IFS= read -r module; do modules+=("$module"); done < <(jq -r '.Require[].Path' "$stage/go-mod.json")
[[ ${#modules[@]} -gt 0 ]] || { echo 'No pinned module requirements found.' >&2; exit 2; }
go list -mod=readonly -m -json "${modules[@]}" > "$stage/modules.jsonl"
go env GOROOT > "$stage/goroot"
go env GOVERSION > "$stage/go-version"
cat > "$stage/bundle.go" <<'GO'
package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type module struct {
	Path string
	Version string
	Sum string
}

type listedModule struct {
	Path string
	Version string
	Sum string
	Dir string
	Replace *listedModule
}

func must(err error) {
	if err != nil { panic(err) }
}

func read(path string) []byte {
	b, err := os.ReadFile(path)
	must(err)
	return b
}

// Keep complete legal files, including nested/vendor notices, not URL substitutes.
func legal(name string) bool {
	name = strings.ToLower(name)
	for _, stem := range []string{"license", "licence", "copying", "notice", "copyright", "authors", "patents"} {
		if name == stem || strings.HasPrefix(name, stem+".") || strings.HasPrefix(name, stem+"-") || strings.HasPrefix(name, stem+"_") {
			return true
		}
	}
	return name == "unlicense"
}

func main() {
	root, stage, version := os.Args[1], os.Args[2], os.Args[3]
	files := map[string]string{}
	copyFile := func(name, source string) { files[name] = source }
	collect := func(prefix, dir string, all bool) {
		must(filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil { return err }
			if entry.IsDir() { return nil }
			rel, err := filepath.Rel(dir, path)
			if err != nil { return err }
			// Also retain every file in directories named LICENSES or licenses.
			inLicenses := false
			for _, part := range strings.Split(filepath.ToSlash(filepath.Dir(rel)), "/") {
				if strings.EqualFold(part, "licenses") { inLicenses = true }
			}
			if !all && !legal(entry.Name()) && !inLicenses { return nil }
			if !entry.Type().IsRegular() { return fmt.Errorf("nonregular bundled file: %s", path) }
			copyFile(prefix+"/"+filepath.ToSlash(rel), path)
			return nil
		}))
	}
	goVersion := strings.TrimSpace(string(read(filepath.Join(stage, "go-version"))))
	goroot := strings.TrimSpace(string(read(filepath.Join(stage, "goroot"))))
	copyFile("go/LICENSE", filepath.Join(goroot, "LICENSE"))
	collect("go", goroot, false)
	must(os.WriteFile(filepath.Join(stage, "VERSION"), []byte(goVersion+"\n"), 0644))
	copyFile("go/VERSION", filepath.Join(stage, "VERSION"))
	for _, name := range []string{"LICENSE", "THIRD_PARTY_NOTICES.md", "go.mod", "go.sum", "docs/releasing.md", "scripts/generate-bpf.sh", "scripts/licenses.sh", "scripts/release.sh", "ebpf/lifecycle.bpf.c", "ebpf/minimal.h", "ebpf/NOTICE"} {
		copyFile(name, filepath.Join(root, name))
	}
	input, err := os.Open(filepath.Join(stage, "modules.jsonl"))
	must(err)
	defer input.Close()
	decoder := json.NewDecoder(input)
	var modules []module
	for {
		var m listedModule
		err := decoder.Decode(&m)
		if err == io.EOF { break }
		must(err)
		if m.Replace != nil { panic("release license bundling does not accept replaced modules: "+m.Path) }
		if m.Dir == "" || m.Version == "" || m.Sum == "" {
			panic("missing pinned module cache or checksum for "+m.Path+"; populate reviewed dependencies with GOWORK=off go mod download first")
		}
		prefix := "modules/"+m.Path+"@"+m.Version
		// A root license is mandatory; nested notices alone are insufficient.
		entries, err := os.ReadDir(m.Dir)
		must(err)
		rootLicense := false
		for _, entry := range entries {
			lower := strings.ToLower(entry.Name())
			if legal(entry.Name()) && (strings.HasPrefix(lower, "licen") || strings.HasPrefix(lower, "copying") || lower == "unlicense") && entry.Type().IsRegular() {
				rootLicense = true
			}
		}
		if !rootLicense { panic("missing complete root license in pinned cache: "+m.Path+"@"+m.Version) }
		// Retain complete pinned sources too: embedded copyright and mixed-license
		// notices need not live in files named LICENSE or NOTICE.
		collect(prefix, m.Dir, true)
		modules = append(modules, module{Path: m.Path, Version: m.Version, Sum: m.Sum})
	}
	sort.Slice(modules, func(i, j int) bool { return modules[i].Path < modules[j].Path })
	inventory, err := json.MarshalIndent(struct {
		Version string `json:"version"`
		GoVersion string `json:"go_version"`
		Modules []module `json:"modules"`
	}{version, goVersion, modules}, "", "  ")
	must(err)
	must(os.WriteFile(filepath.Join(stage, "inventory.json"), append(inventory, '\n'), 0644))
	copyFile("inventory.json", filepath.Join(stage, "inventory.json"))
	var names []string
	for name := range files { names = append(names, name) }
	sort.Strings(names)
	output, err := os.OpenFile(filepath.Join(stage, "bundle.tar.gz"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	must(err)
	gzipWriter := gzip.NewWriter(output)
	gzipWriter.Header.OS = 255
	tarWriter := tar.NewWriter(gzipWriter)
	for _, name := range names {
		mode := int64(0644)
		if strings.HasPrefix(name, "scripts/") { mode = 0755 }
		input, err := os.Open(files[name])
		must(err)
		stat, err := input.Stat()
		must(err)
		if !stat.Mode().IsRegular() { panic("nonregular bundled file: "+files[name]) }
		must(tarWriter.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: stat.Size(), ModTime: time.Unix(0, 0), Format: tar.FormatPAX}))
		_, err = io.Copy(tarWriter, input)
		must(err)
		must(input.Close())
	}
	must(tarWriter.Close())
	must(gzipWriter.Close())
	must(output.Close())
}
GO
# This standard-library-only helper needs no third-party license CLI or archive tool.
go run -mod=readonly "$stage/bundle.go" "$root" "$stage" "$version"
name="systems-broker_${version}_licenses.tar.gz"
if command -v sha256sum >/dev/null; then
  sha=$(sha256sum "$stage/bundle.tar.gz" | awk '{print $1}')
elif command -v shasum >/dev/null; then
  sha=$(shasum -a 256 "$stage/bundle.tar.gz" | awk '{print $1}')
else
  echo 'Install sha256sum or shasum before packaging licenses.' >&2
  exit 2
fi
printf '%s  %s\n' "$sha" "$name" > "$stage/checksum"
mv -- "$stage/bundle.tar.gz" "$out/$name"
mv -- "$stage/checksum" "$out/$name.sha256"
printf 'Packaged retained licenses and BPF sources in %s/%s\n' "$out" "$name"
