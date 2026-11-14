# Releasing

## Prerequisites and packaging

Use Go 1.27.4 on `PATH`, Bash, Git, `jq`, and either `sha256sum` or `shasum`. Set `GOWORK=off` and `GOTOOLCHAIN=local`. Run from a reviewed Git checkout with a real commit. Review dependency changes, licenses, native acceptance, vulnerabilities, and benchmark evidence before publishing; cross-compilation alone establishes none of those results.

Populate the pinned Go module cache through Go's normal reviewed module-download workflow before packaging. For an empty cache:

```sh
GOWORK=off GOTOOLCHAIN=local go mod download
GOWORK=off GOTOOLCHAIN=local bash scripts/release.sh v0.1.0
```

The download uses the configured Go proxy/checksum trust settings and `go.sum`; it is not an arbitrary license download. Review any required sum changes before releasing. Builds use `-mod=readonly`. License packaging itself sets `GOPROXY=off` and `GOSUMDB=off`, uses only already-cached module files and the installed Go distribution, and fails when required cached sources, module checksums, or root license texts are absent. It rejects module replacements rather than misattributing local source as an upstream release. No third-party license CLI or network license lookup is required.

The script produces six CGO-disabled broker binaries for Linux, macOS, and Windows on amd64/arm64. It stages all builds, the license/source bundle, manifest, and checksums before replacing any final release outputs. Failure before publication leaves previous named outputs untouched and removes temporary staging. Publication uses individual same-filesystem renames, not an atomic directory swap: do not serve or distribute the output directory while packaging runs. Existing unrelated output files are not removed; publish only this invocation's named assets from a dedicated release directory.

`OUT_DIR` defaults to `dist`. `BUILD_COMMIT` and `BUILD_TIME` retain their existing meanings; supply only truthful controlled values. See [development](development.md#builds-and-artifact-contract) for the unchanged bootstrap manifest schema and binary naming contract.

## License/source bundle

Additional release assets are:

- `systems-broker_VERSION_licenses.tar.gz`
- `systems-broker_VERSION_licenses.tar.gz.sha256`

The existing `manifest.json` still lists only six broker binaries. `SHA256SUMS` still covers those binaries and the manifest. The separate `.sha256` file covers the license/source archive and does not alter bootstrap artifact selection.

The archive contains:

- The project [MIT license](../LICENSE), [component notices](../THIRD_PARTY_NOTICES.md), `go.mod`, and `go.sum`.
- The actual build Go distribution's complete `LICENSE`, `PATENTS` and other discovered legal files, including nested/vendor notices, under `go/`.
- Complete cached sources for every direct and indirect requirement in `go.mod`, under `modules/MODULE@VERSION/`. Keeping sources preserves per-file copyright, SPDX declarations, nested licenses, and notices that are not named `LICENSE`. This deliberately includes non-release-platform dependencies; it excludes unrelated module graph tooling/test-only dependencies not required by this module.
- `inventory.json`, with release version, actual Go version, and selected module paths, versions, and Go module checksums. These are Go's module checksums, not archive file SHA-256 digests.
- Original `ebpf/lifecycle.bpf.c`, `ebpf/minimal.h`, `ebpf/NOTICE`, `scripts/generate-bpf.sh`, these instructions, and packaging scripts.

The archive uses sorted paths, fixed file modes, zero ownership, epoch tar timestamps, and a gzip header without host/time metadata.

Two clean-source builds of `3237750fd6ab31f6b4b3cc84329a8d4f4e438721`, with Go 1.27.4 on Darwin arm64 and fixed `BUILD_TIME=2026-11-14T13:48:00Z`, produced matching SHA-256 values for all ten release assets: six binaries, manifest, checksum set, license/source archive, and its checksum. Every binary reported `CGO_ENABLED=0`, the expected OS/architecture and source revision, and `vcs.modified=false`. Both checksum sets and the archive's 13 pinned modules/3,185 files were verified. See [raw reproducibility proof](evidence/release-d95-reproducibility.txt).

Native release binaries also completed real SDK host-metrics requests on Darwin arm64 and isolated, non-root Linux arm64; [smoke evidence](evidence/release-d95-native-sdk.json) records conditions without host identities. These results do not promise reproducibility across other toolchains, hosts, mutable BPF build images, or inputs.

To compare a reviewed source revision locally, keep metadata fixed across both invocations:

```sh
export BUILD_COMMIT="$(git rev-parse HEAD)"
export BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
OUT_DIR=dist-a bash scripts/release.sh v0.1.0
OUT_DIR=dist-b bash scripts/release.sh v0.1.0
cmp dist-a/SHA256SUMS dist-b/SHA256SUMS
cmp dist-a/systems-broker_v0.1.0_licenses.tar.gz dist-b/systems-broker_v0.1.0_licenses.tar.gz
```

For license-only packaging, with the same populated cache:

```sh
GOWORK=off GOTOOLCHAIN=local bash scripts/licenses.sh v0.1.0
```

Verify both checksum sets before distribution:

```sh
(cd dist && sha256sum --check --strict SHA256SUMS)
(cd dist && sha256sum --check --strict systems-broker_v0.1.0_licenses.tar.gz.sha256)
```

On macOS without `sha256sum`, use `shasum -a 256 --check FILE` for each checksum file. Checksums alone do not authenticate a publisher. A signature over the broker manifest does not cover this separate archive; distribute its checksum through an authenticated release channel or sign it separately if required by release policy.

## BPF source and notices

Project-authored Go code is MIT licensed. Dependencies retain their own BSD, MIT, Apache-2.0, and per-file terms; this project does not relicense them. In particular, both purego and numcpus have Apache-2.0 module licenses, and purego also retains BSD-licensed Go-derived files. Consult the complete bundled texts rather than treating the component table as a replacement.

Project-authored BPF source offers MIT OR GPL-2.0-only. Releases distribute the project additions under the MIT alternative, with the full MIT text in `LICENSE`. The ELF license string `Dual MIT/GPL` is the Linux kernel's recognized tag, not a substitute for the source license expressions or a declaration that unrelated dependencies are compatible. `minimal.h` also retains the full libbpf BSD-2-Clause attribution, conditions, and disclaimer in its header and `ebpf/NOTICE`; preserve that notice with source and in materials accompanying binary distribution, even when using the MIT alternative.

To regenerate the optional Linux little-endian CO-RE BPF object from an extracted bundle:

```sh
bash scripts/generate-bpf.sh
```

Docker and access to the generation image/package repositories are needed by the current generator. It compiles `ebpf/lifecycle.bpf.c` against the bundled `ebpf/minimal.h`, using `clang -target bpfel -mcpu=v3 -O2 -g -Wall -Werror`, path remapping, and `llvm-strip -g`. Output is `internal/platform/tracing/lifecycle_bpfel.o`; no kernel headers or target host compiler are needed. The generator defaults to `debian:trixie-slim` and installs distribution clang/LLVM when absent. That mutable image/package input is a known reproducibility limit. Supply a reviewed `BPF_BUILD_IMAGE` with the required tools when controlling those inputs. Regeneration is separate from license packaging and is not evidence of kernel/runtime acceptance.

## Draft publication

The release workflow pins Go 1.27.4, builds and verifies both checksum sets, uploads the complete named assets, and creates a draft GitHub release only after packaging succeeds. Before promotion, review native platform acceptance, benchmark evidence, limitations, dependency/license/vulnerability review, authenticity policy, and owner approval. Never publish credentials, host inventories, or private signing material.

For `v0.1.0`, GitHub rejected the hosted packaging job before any step ran because of the account's billing/spending limit. The six binaries and four metadata/compliance assets from the locally reproduced, accepted source were uploaded to a [private draft](https://github.com/omniviewdev/systems-broker/releases/tag/untagged-f7684d488b84a06627a2) instead. All ten uploaded byte sizes and GitHub-computed SHA-256 values match the local assets. See [remote verification](evidence/release-d95-published.json) and [exact hosted-runner rejection](evidence/release-workflow-billing-block.json). No billing settings were changed, no public promotion occurred, and this workaround does not establish successful hosted execution of the packaging workflow.
