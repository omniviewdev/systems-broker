# Releasing

## Prerequisites and packaging

Use Go 1.27.4 on `PATH`, Bash, Git, `jq`, and either `sha256sum` or `shasum`. Set `GOWORK=off` and `GOTOOLCHAIN=local`. Run from a reviewed Git checkout with a real commit. Review dependency changes, licenses, native acceptance, vulnerabilities, and benchmark evidence before publishing; cross-compilation alone establishes none of those results.

Populate the pinned Go module cache through Go's normal reviewed module-download workflow before packaging. For an empty cache:

```sh
GOWORK=off GOTOOLCHAIN=local go mod download
GOWORK=off GOTOOLCHAIN=local bash scripts/release.sh v0.2.0
```

The download uses the configured Go proxy/checksum trust settings and `go.sum`; it is not an arbitrary license download. Review any required sum changes before releasing. Builds use `-mod=readonly`. License packaging itself sets `GOPROXY=off` and `GOSUMDB=off`, uses only already-cached module files and the installed Go distribution, and fails when required cached sources, module checksums, or root license texts are absent. It rejects module replacements rather than misattributing local source as an upstream release. No third-party license CLI or network license lookup is required.

The script produces six CGO-disabled broker binaries for Linux, macOS, and Windows on amd64/arm64. It stages all builds, the license/source bundle, manifest, and checksums before replacing any final release outputs. Failure before publication leaves previous named outputs untouched and removes temporary staging. Publication uses individual same-filesystem renames, not an atomic directory swap: do not serve or distribute the output directory while packaging runs. Existing unrelated output files are not removed; publish only this invocation's named assets from a dedicated release directory.

`OUT_DIR` defaults to `dist`. `BUILD_COMMIT` and `BUILD_TIME` retain their existing meanings; supply only truthful controlled values. See [development](development.md#builds-and-artifact-contract) for the unchanged bootstrap manifest schema and binary naming contract.

## License/source bundle

Additional release assets are:

- `systems-broker_VERSION_licenses.tar.gz`
- `systems-broker_VERSION_licenses.tar.gz.sha256`

`manifest.json` lists only the six broker binaries, so the archive does not alter bootstrap artifact selection. `SHA256SUMS` covers the six binaries, the manifest and the archive, so its signature covers every release file. The separate `.sha256` file covers the archive alone.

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
OUT_DIR=dist-a bash scripts/release.sh v0.2.0
OUT_DIR=dist-b bash scripts/release.sh v0.2.0
cmp dist-a/SHA256SUMS dist-b/SHA256SUMS
cmp dist-a/systems-broker_v0.2.0_licenses.tar.gz dist-b/systems-broker_v0.2.0_licenses.tar.gz
```

`SHA256SUMS` lists the archive too, so the first `cmp` covers every file. To rebuild a published release, check out its tag and take `BUILD_TIME` from `build.time` in its `manifest.json`; the release workflow records the real build time.

For license-only packaging, with the same populated cache:

```sh
GOWORK=off GOTOOLCHAIN=local bash scripts/licenses.sh v0.2.0
```

Verify both checksum sets before distribution:

```sh
(cd dist && sha256sum --check --strict SHA256SUMS)
(cd dist && sha256sum --check --strict systems-broker_v0.2.0_licenses.tar.gz.sha256)
```

On macOS without `sha256sum`, use `shasum -a 256 --check FILE` for each checksum file. Checksums alone do not authenticate a publisher; the signatures below do.

## BPF source and notices

Project-authored Go code is MIT licensed. Dependencies retain their own BSD, MIT, Apache-2.0, and per-file terms; this project does not relicense them. In particular, both purego and numcpus have Apache-2.0 module licenses, and purego also retains BSD-licensed Go-derived files. Consult the complete bundled texts rather than treating the component table as a replacement.

Project-authored BPF source offers MIT OR GPL-2.0-only. Releases distribute the project additions under the MIT alternative, with the full MIT text in `LICENSE`. The ELF license string `Dual MIT/GPL` is the Linux kernel's recognized tag, not a substitute for the source license expressions or a declaration that unrelated dependencies are compatible. `minimal.h` also retains the full libbpf BSD-2-Clause attribution, conditions, and disclaimer in its header and `ebpf/NOTICE`; preserve that notice with source and in materials accompanying binary distribution, even when using the MIT alternative.

To regenerate the optional Linux little-endian CO-RE BPF object from an extracted bundle:

```sh
bash scripts/generate-bpf.sh
```

Docker and access to the generation image/package repositories are needed by the current generator. It compiles `ebpf/lifecycle.bpf.c` against the bundled `ebpf/minimal.h`, using `clang -target bpfel -mcpu=v3 -O2 -g -Wall -Werror`, path remapping, and `llvm-strip -g`. Output is `internal/platform/tracing/lifecycle_bpfel.o`; no kernel headers or target host compiler are needed. The generator defaults to `debian:trixie-slim` and installs distribution clang/LLVM when absent. That mutable image/package input is a known reproducibility limit. Supply a reviewed `BPF_BUILD_IMAGE` with the required tools when controlling those inputs. Regeneration is separate from license packaging and is not evidence of kernel/runtime acceptance.

## Release workflow

Pushing a tag `vX.Y.Z` that is on `main` starts [the release workflow](../.github/workflows/release.yml). To run it again for an existing tag, use `gh workflow run release.yml --ref vX.Y.Z`. The version always comes from the tag. Write the release notes first, as `docs/releases/vX.Y.Z.md`: the workflow fails without them. Tag a commit only after all hosted checks of its push to `main` have passed: the workflow refuses to build before that.

The workflow has two jobs:

- `build` has read access only and no secret. It fails unless every hosted check in its `REQUIRED_CHECKS` list succeeded on the tagged commit (read through the GitHub check-runs API; keep the list in step with the job names of the other workflows), the tag points to the commit of the run and that commit is on `main`, the notes exist, and `pkg/bootstrap/release.pub.pem` starts with an Ed25519 public key. It runs the Linux tests, builds the release with Go 1.27.4, verifies both checksum sets and uploads the files as a workflow artifact.
- `sign` runs in the GitHub environment `release`, which holds the secret `RELEASE_SIGNING_KEY`. It runs no code of the repository or its dependencies: only a few lines of shell with `openssl`, `jq` and `gh`, and pinned GitHub actions. It downloads the artifact and checks that it holds exactly the expected files, that they match `SHA256SUMS`, and that the manifest names the six binaries of this tag and commit. It takes the public key and the notes from the tagged commit through the GitHub API, never from the artifact. It writes the key to a mode-0600 file in `$RUNNER_TEMP`, checks that the key is the private part of the first committed public key, signs `manifest.json` and `SHA256SUMS`, and removes the file, also after a failure. It then verifies both signatures with the committed public key, creates build provenance attestations for every file in `SHA256SUMS`, and creates a **draft** release with all files and the notes.

Before you publish the draft, review native platform acceptance, benchmark evidence, limitations, dependency, licence and vulnerability review, and owner approval. Never publish credentials, host inventories, or private signing material.

### Repository settings

- Environment `release` with deployment rule "Selected branches and tags" and the single tag rule `v*`, so that only a run for a `v*` tag can read its secret. Add a required reviewer if a second person is available: a person then approves each signing.
- Secret `RELEASE_SIGNING_KEY` in that environment only: the Ed25519 private key as PEM, PKCS#8 (`-----BEGIN PRIVATE KEY-----`).
- A tag ruleset for `v*` that lets only maintainers create, move or delete release tags. The environment trusts any `v*` tag, and a tag selects the workflow file that runs, so whoever can push such a tag can use the key.

## Signatures and the release key

A release has two detached signatures: `manifest.json.sig` and `SHA256SUMS.sig`. Each holds the 64 raw bytes of an Ed25519 signature of the exact file. Programs check the manifest with `bootstrap.ParseReleaseManifest` (see [bootstrap](bootstrap.md#release-manifest-and-verification)); people check `SHA256SUMS` with `openssl` and then the files with `sha256sum`.

The trusted public keys are in [`pkg/bootstrap/release.pub.pem`](../pkg/bootstrap/release.pub.pem), embedded into the Go package and returned by `bootstrap.ReleasePublicKeys()`. The key id is the SHA-256 of the key's DER encoding (SubjectPublicKeyInfo):

```sh
openssl pkey -pubin -in pkg/bootstrap/release.pub.pem -outform DER | sha256sum
```

The current release key has the id `6ce5a0b8cce345f8fd8a09cba963228ab1f73b1833a457f2dfda0fbcf2439cfa`. The same id is in [SECURITY.md](../SECURITY.md), the README and the release notes. All of these live in this repository, so someone who can change the repository can change the key and its id together. An idea, not done yet: publish the key id also outside the repository, for example on the GitHub release page and in the profile README of the `omniviewdev` organization.

To verify a download:

```sh
openssl pkeyutl -verify -pubin -inkey release.pub.pem -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig
openssl pkeyutl -verify -pubin -inkey release.pub.pem -rawin -in manifest.json -sigfile manifest.json.sig
sha256sum --check --strict --ignore-missing SHA256SUMS
gh attestation verify systems-broker_v0.2.0_linux_amd64 --repo omniviewdev/systems-broker
```

`openssl` needs version 3.0 or later for `-rawin` with Ed25519.

### Build provenance attestations

The `sign` job also creates GitHub artifact attestations with `actions/attest-build-provenance`. They need only `id-token: write` and `attestations: write` in that job; the `build` job, which runs repository code, cannot request them. An attestation, signed through Sigstore, ties each file to this repository, the workflow, the tag and the commit; `gh attestation verify` checks it without our key. That still holds if our key is lost, and it shows a file was built by this workflow rather than signed elsewhere with a stolen key. The cost: one more pinned action to update, a release that fails when Sigstore or the attestation API is down, and a permanent public entry in the Sigstore transparency log for each release.

### Change of the key

`release.pub.pem` holds one or more PEM `PUBLIC KEY` blocks. The first block is the key that signs new releases; the workflow verifies with it and refuses a secret that does not match it. `bootstrap.ParseReleaseManifest` accepts a signature by any block. To change the key:

1. Make the new key pair on a trusted machine with `openssl genpkey -algorithm ed25519 -out key.pem` (PEM, PKCS#8). Store the content of `key.pem` as a second secret `RELEASE_SIGNING_KEY_NEXT` of the `release` environment, append `openssl pkey -in key.pem -pubout` to `release.pub.pem` as a second block, and delete `key.pem`. Add its key id to this document, `SECURITY.md` and the README. Release this, still signed with the old key. Programs built with that version trust both keys.
2. Later, move the new block to the first place, change `secrets.RELEASE_SIGNING_KEY` to `secrets.RELEASE_SIGNING_KEY_NEXT` in the workflow, delete the old secret, and release with the new key. Programs built before step 1 reject this release, so the release notes must say so.
3. Remove the old block once no supported version needs it.

The private key exists only as the secret `RELEASE_SIGNING_KEY`; there is no other copy, and GitHub does not show a secret again. If it is lost, for example because the secret or the environment was deleted, no release can be signed for step 1. Make a new key pair on a trusted machine with `openssl genpkey -algorithm ed25519 -out key.pem` (PEM, PKCS#8), store the content of `key.pem` as the new secret `RELEASE_SIGNING_KEY`, and delete `key.pem`. Replace the first block of `release.pub.pem` with `openssl pkey -in key.pem -pubout` before you delete it, update the key id here, in `SECURITY.md` and in the README, and release. Programs built before that release reject it and every later release until they upgrade; its release notes must say so.

A key cannot be revoked in a program that is already built: every key embedded in it stays trusted for as long as the program exists. Removing a block affects only programs built afterwards. A security advisory is the only way to reach users of older builds.

If the private key leaks, skip the waiting: remove its block, publish a security advisory with its key id, and release with a new key. Until a program upgrades, it still accepts manifests signed with the leaked key, forged ones included, and rejects releases signed with the new key.

### Local dry run

The workflow commands can run on a workstation with a throwaway key. Never use the real key outside the `release` environment.

```sh
openssl genpkey -algorithm ed25519 -out "$tmp/key.pem"
openssl pkey -in "$tmp/key.pem" -pubout -out pkg/bootstrap/release.pub.pem
BUILD_TIME=2026-12-28T00:00:00Z OUT_DIR="$tmp/dist" bash scripts/release.sh v0.2.0
for file in manifest.json SHA256SUMS; do
  openssl pkeyutl -sign -inkey "$tmp/key.pem" -rawin -in "$tmp/dist/$file" -out "$tmp/dist/$file.sig"
done
```

Build in a throwaway clone that commits the throwaway public key, so that `vcs.modified` stays false, and never commit that key to the repository.

## History

For `v0.1.0`, GitHub rejected the hosted packaging job before any step ran. The six binaries and four metadata/compliance assets from the locally reproduced, accepted source were uploaded to a draft release instead. All ten uploaded byte sizes and GitHub-computed SHA-256 values match the local assets; see [remote verification](evidence/release-d95-published.json). The draft was never published and has no users, and this workaround does not establish successful hosted execution of the packaging workflow. `v0.2.0` is the first public release.
