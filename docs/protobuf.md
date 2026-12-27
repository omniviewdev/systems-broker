# Protobuf schema quality

`api/proto/broker/v1/broker.proto` is the handwritten source of the `broker.v1`
contract. `api/proto/broker/policy/v1alpha1` holds the canonical collection
policy schema, its grant and fixture formats; bindings live in
`api/policy/v1alpha1`. See [collection policies](collection-policies.md). Keep messages expanded, one field per line, with useful leading comments.
Generated Go bindings live in `api/v1`; never edit those bindings manually.

## Pinned tools and commands

Use **Buf v1.75.0**, released on 2026-10-22. `scripts/proto.sh` downloads the official
release binary into `.tools`, checks its platform-specific SHA-256 before installation,
and verifies the cached binary before every invocation. It never selects a host
`buf` from `PATH`. The script supports Linux, macOS, and Windows Git Bash on amd64
and arm64, without installing Go dependencies or changing `go.mod` or `go.sum`.
It needs Bash, curl, and either `sha256sum` or `shasum`. The first invocation needs
HTTPS access to GitHub; a verified cached binary works offline.

```sh
make proto-fmt        # Rewrite every schema with the canonical Buf formatter.
make proto-fmt-check  # Print differences and fail without rewriting schemas.
make proto-lint       # Check every schema with STANDARD and COMMENTS.
```

Equivalent direct commands, including on Windows CI:

```sh
bash scripts/proto.sh fmt
bash scripts/proto.sh fmt-check
bash scripts/proto.sh lint
```

`make fmt` formats both Go and Protobuf. `make fmt-check` checks both without
rewriting files. `make lint` checks Protobuf formatting and lint before running the
existing Go quality checks. `make generate` and direct `bash scripts/generate.sh`
format and lint schemas before the existing pinned Docker generation step.
The generator still uses protoc **33.0**, protoc-gen-go **v1.36.11**, and Go **1.26.1**.
Buf's own Go build requirements do not change the broker's Go toolchain.

`.github/workflows/protobuf.yml` runs read-only formatting and lint checks on native
Linux, macOS, and Windows runners. The existing generation CI separately regenerates
bindings and rejects drift. Update Buf's version, all release digests in
`scripts/proto.sh`, and this document together. Obtain binaries and digests from the
[official v1.75.0 release](https://github.com/bufbuild/buf/releases/tag/v1.75.0).
If a cached binary fails verification, remove that exact versioned cache file and
rerun the command; do not disable checksum verification.

## Style and compatibility

`buf.yaml` selects **STANDARD + COMMENTS**, with no excluded rules, files, or paths.
All messages, fields, enums, enum values, and oneofs require leading comments.
Buf's canonical formatter has no local formatting exemptions. Comments should
explain domain meaning, units, identity scope, presence, or collection semantics,
not merely restate the field's type.

The pre-existing v1 enum labels are public generated-code and JSON names. Their
numbers and zero meanings are also compatibility contracts:

- `Code.OK = 0` means success.
- `Operation.LIST = 0` selects LIST.
- `CapabilityStatus.AVAILABLE = 0` means available.
- `EventKind.SNAPSHOT_START = 0` begins a snapshot.
- `SyncState.SYNCHRONIZED = 0` means synchronized.

Renaming these labels to add enum prefixes or `_UNSPECIFIED` would break public
names or falsely describe an existing default. Each existing enum value therefore
has only the applicable symbol-level `ENUM_VALUE_PREFIX` directive; the existing
zero values also have `ENUM_ZERO_VALUE_SUFFIX` directives. Each enum documents the
compatibility rationale once. These are naming compatibility decisions, not
formatting, comment, or general lint exemptions. The public `CPU` message already
passes Buf's acronym-preserving PascalCase check and needs no directive. New
symbols must follow the normal rules; do not copy compatibility directives onto
new declarations.

Never renumber fields, enum values, or oneof alternatives, change zero semantics,
reuse deleted numbers, or rename generated public symbols merely to satisfy lint.
The configured `FILE` breaking policy supports compatibility checks against an
explicit baseline when evolving the API; it is not a substitute for reviewing
wire-version and runtime semantics.

## Domain semantics to preserve

- Optional scalars distinguish unavailable or unrequested values from measured
  zero. Missing `cpu_cores` on a first sample is not zero usage.
- `ProcessRef` identifies a process lifetime using host, boot, namespace, PID, and
  native creation token. PIDs, endpoint tuples, and display names alone are not
  stable identities. Native IDs and tokens must not be reinterpreted as portable
  numeric IDs or timestamps.
- `_bytes`, `_ns`, `_ms`, and `_unix_nano` fields retain their explicit units.
  Monotonic clocks are not Unix timestamps and cannot be compared across hosts or
  boots. Wall clocks can move backward.
- `partial` can describe field-level limits as well as incomplete enumeration.
  `enumeration_complete` has explicit optional presence: absent is unknown, and a
  partial scan without explicit true cannot confirm removals.
- Socket ownership completeness is limited to the collector's stated visible
  scan coverage; missing owners with incomplete coverage means unknown ownership.
- Snapshot start, chunks, and end share a broker instance and stream-local
  sequence. Install replacement state only at the matching end marker. DELETE
  records can carry only the resource ID. LIST cursors do not reserve snapshots
  between requests.

## Compatibility baseline

`v0.1.0` was an unpublished draft with no users, so it is not a compatibility baseline.
The baseline starts with the first public release, `v0.2.0`. The `breaking` job in
`.github/workflows/protobuf.yml` runs `buf breaking` (rule set `FILE`) against the latest
`vMAJOR.MINOR.PATCH` release tag from `v0.2.0` on. While no such tag exists, it prints that
fact and succeeds without comparing. Run the same check locally with
`bash scripts/proto.sh breaking .git#tag=<tag>`.

See [protocol](protocol.md), [runtime](runtime.md), [processes](processes.md), and
[networking](networking.md) for the full behavioral contracts.
