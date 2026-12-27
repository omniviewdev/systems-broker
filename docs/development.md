# Development

## Environment

Use Go 1.27.4 with `GOWORK=off` so a neighboring workspace cannot alter this standalone module. The module's Go language baseline is 1.27; its minimum build toolchain is 1.27.4. CI and tooling set `GOTOOLCHAIN=local` to avoid implicit toolchain downloads, so install the pinned toolchain on `PATH` before invoking them. Docker is required only for Protobuf generation and chosen container integration environments, not for running a built broker. Docker 29.9.2 with Linux arm64 is available in the initial development environment; this is not a platform test result.

The build minimum includes the rooted-filesystem fixes in [GO-2026-4970](https://vuln.go.dev/ID/GO-2026-4970.json), which affects `os.OpenInRoot` and was fixed on this branch in Go 1.27.0-rc.2, and [GO-2026-6604](https://vuln.go.dev/ID/GO-2026-6604.json), which covers Windows junction escapes in `os.Root` operations and was fixed in Go 1.27.2. Development, CI, generator containers, and release builds use Go 1.27.4. Historical evidence records the toolchain actually used and is not retroactively upgraded.

Release tooling also requires Bash, Git, `jq`, and either `sha256sum` or `shasum`. GNU Make runs the provided targets. Native tests require each OS, not merely a cross compiler. Linux race tests require a working C compiler because Go's race runtime needs CGO; shipped broker artifacts use `CGO_ENABLED=0` separately.

```sh
export GOWORK=off
export GOTOOLCHAIN=local
mkdir -p .tools
GOWORK=off go build -o .tools/broker ./cmd/broker
GOWORK=off go build -o .tools/brokerctl ./cmd/brokerctl
```

On Windows, use `.exe` names and native path conventions. Build commands describe development workflow; no successful execution is implied by these examples.

## Generated contracts

`api/proto/broker/v1/broker.proto` is the schema source. Commit generated Go source under `api/v1`, never a generator executable or release binary. Keep removed field numbers reserved, review field-presence changes, and run compatibility fixtures for protocol changes. The generated field corresponding to schema `Capability.descriptor` is named `Descriptor_` in Go because of a generated legacy method collision.

```sh
make generate
```

`scripts/generate.sh` builds a version-pinned generator container using Go 1.27.4, Protobuf compiler 33.0, and `protoc-gen-go` 1.36.11. Protoc archives for Linux amd64/arm64 have pinned SHA-256 digests from the upstream release assets. The container installs build utilities from Debian; the base image uses a fixed version tag rather than an immutable image digest. Toolchain updates must review that remaining supply-chain trust boundary. Generated output must remain stable under the pinned compiler/plugin pair.

Generation runs without network after image construction, mounts the repository, and uses the invoking UID/GID. Exact generation arguments are:

```sh
protoc --go_out=. \
  --go_opt=module=github.com/omniviewdev/systems-broker \
  api/proto/broker/v1/broker.proto
```

The host Homebrew `protoc` currently fails to load a missing Abseil dynamic library. Do not rely on it or replace the pinned workflow with whatever compiler happens to be installed. The container workflow avoids this host dependency. Image construction needs HTTPS access to the Go module proxy/checksum database, Debian repositories, and upstream Protobuf releases. Generation itself needs only Docker and the built image.

## Checks

Run checks after related changes have landed, not in the middle of parallel file edits. The integration owner performs the combined verification and records actual results in the [implementation ledger](implementation-plan.md).

```sh
make fmt-check
make vet
make test
make integration
make race
FUZZ_TIME=30s make fuzz
make bench
```

`make fmt-check` reports files requiring `gofmt` without changing them. `make test` runs native unit/platform tests. `make integration` adds the `integration` build tag; test environments must supply the actual services and facilities a test requires. A skipped systemd, SSH, permission, tracing, or platform test is not acceptance evidence. `make race` exercises the race detector. `make fuzz` discovers every compiled `Fuzz*` target and runs each separately; absence of targets fails the command instead of creating a false coverage claim. Fuzzing runs on Linux CI with bounded time and parallelism.

Fixture tests are appropriate for malformed native data, pagination, identities, loss, and deterministic replay. Native integration tests must use real kernel/service/SSH interfaces. Do not invent telemetry to make a capability test pass. Add parser/decoder fuzz targets and hot-path benchmarks alongside substantive implementation. Preserve representative workloads instead of weakening tests or benchmarks to meet an aspiration.

CI runs on GitHub-hosted runners only. Every push and pull request runs native tests and `go vet` on Linux, macOS, and Windows for amd64 and arm64, golden lint on three systems, Protobuf format and lint, Linux integration tests with a real SSH server, the race detector, fuzzing, generator drift, and a build, vet, and race test of Systems Console against this broker. Pushes also run the real Windows SSH and native systemd workflows. No check needs a secret, and no checkout keeps Git credentials; a pull request from a fork runs with a read-only token. The newest changes were compiled and linted for macOS and Windows, but not run there before hosted CI first passes on them. Native macOS, Windows and ARM jobs must pass before the first public release. A workflow definition is not an observed run. One hosted architecture does not validate another; Windows arm64, macOS architecture-specific behavior, privileged tracing, and remote launch require explicit native evidence. Cross-compilation never establishes platform support.

## Adding a probe

Implement the existing interfaces in `pkg/extension`; do not introduce dynamic Go plugins. Supply a truthful typed descriptor and capability status. Return immutable generated `Batch`/`Record` values, preserve explicit field presence and provenance, honor context cancellation, close native resources, and bound native enumeration at 65536 records. Report truncation or restricted visibility in metadata rather than pretending a partial collection is complete.

The runtime owns common list pagination (default 256, maximum 4096), compatible shared collection, snapshot differencing, and bounded history. A probe must not implement a second incompatible pagination/watch framework. Typed actions require the separate action interface and independent default-deny policy. Native event producers must define sequence scope, coverage, loss, and cleanup. Confirm request-field/filter support; reject unsupported input rather than silently ignoring it.

Use documented kernel virtual filesystems, native APIs, or structured IPC. A library helper is acceptable only if its selected code path does not shell out for telemetry. Account enumeration must identify local/enterprise scope. Namespace limitations, inaccessible processes, socket ownership gaps, and polling misses must remain visible.

## Builds and artifact contract

```sh
VERSION=v0.1.0 make release
# Equivalent:
bash scripts/release.sh v0.1.0
```

Run releases from a Git checkout with a real commit. The script requires a safe version identifier, uses `-mod=readonly`, and fails on any build error or required module update. Resolve and review module sums before release. `OUT_DIR` defaults to ignored `dist/`. Temporary staging is removed on exit; named outputs are published only after all six broker builds succeed. This is not an atomic directory swap, so distribute a completed release directory rather than serving it while the script runs.

Artifact names are `systems-broker_VERSION_OS_ARCH`, with `.exe` on Windows. Targets are Linux/macOS/Windows × amd64/arm64, built using `CGO_ENABLED=0`, `-trimpath`, VCS metadata, and stripped symbol/debug tables. This script packages the broker only; build `brokerctl` separately for development. A native dependency that cannot build without CGO must fail visibly, not silently change the advertised build model.

`manifest.json` has this contract:

```json
{
  "schema_version": 1,
  "artifacts": [
    {
      "name": "systems-broker_v0.1.0_linux_arm64",
      "platform": "linux",
      "arch": "arm64",
      "version": "v0.1.0",
      "sha256": "<64 lowercase hexadecimal characters>",
      "size": 123,
      "protocol": {"min": 1, "max": 1},
      "build": {
        "commit": "<Git commit>",
        "time": "<RFC3339 UTC time>",
        "go_version": "<Go toolchain version>"
      }
    }
  ]
}
```

The example is a shape, not a valid deployable artifact. Actual manifests contain six real artifacts and real digests/sizes. `SHA256SUMS` covers binaries and manifest. `BUILD_COMMIT` and `BUILD_TIME` may supply externally controlled metadata; do not set them to false values. `-trimpath` and pins improve repeatability but do not prove bit-for-bit reproducibility. No reproducibility or static-native-functionality claim is accepted without observed comparison/runtime checks.

Checksum verification is relative to a trusted manifest or checksum file:

```sh
(cd dist && sha256sum --check --strict SHA256SUMS)
```

For optional authenticity, generate a detached Ed25519 signature over the exact `manifest.json` bytes and distribute the trusted public key out of band. The SDK verifier must receive that key and enforce signature verification when configured. Do not add a signature member to the manifest or reformat the signed bytes afterward. Release tooling does not generate or store private signing keys, sign automatically, or claim that unsigned digests authenticate a publisher.

The release workflow builds a pushed version tag or an explicitly selected existing tag and creates a **draft** GitHub release. It fails before building when the tag's commit is not on `main`. It does not promote artifacts to supported platforms. Require native CI and platform acceptance evidence, reviewed notes/limitations, dependency/license/vulnerability review, optional signature/trust setup, and owner approval before publication. Never commit generated executables or publish credentials, private keys, test secrets, or host inventories.

## Dependency and security maintenance

Keep dependencies justified by actual native code paths and review the final transitive graph and licenses. Module sums protect downloaded module integrity but do not replace vulnerability review. Pin action revisions and generation versions. Any new privileged action, external listener, persistent state, bootstrap behavior, native ABI dependency, or transport needs a security-boundary review. See [security](security.md) for current trust assumptions and known verification gaps.
