# Systems Broker

An in-progress, standalone Go systems API for ephemeral execution over SSH. The intended path is native OS telemetry → typed Protobuf → multiplexed SSH stdio → Go SDK. No permanent agent, default network listener, shell-output telemetry parsing, or UI dependency.

**Development status:** this new repository is private. All milestones remain pending acceptance until actual integration results are recorded. Do not treat generated contracts, CI configuration, cross-compiled artifacts, or this README as production-readiness or platform-support evidence. Windows runtime support, advanced tracing, native architecture coverage, secure deployment, and performance require explicit verification. See the [acceptance ledger](docs/implementation-plan.md) and [platform support](docs/platform-support.md).

## Development usage

Requires Go 1.26.1. These commands describe the development CLI surface; APIs and commands may change before a release. Build and run only in a trusted development environment until security and runtime acceptance are recorded.

```sh
export GOWORK=off
mkdir -p .tools
go build -o .tools/broker ./cmd/broker
go build -o .tools/brokerctl ./cmd/brokerctl

.tools/brokerctl capabilities --local --broker .tools/broker --json
.tools/brokerctl processes list --local --broker .tools/broker
.tools/brokerctl processes watch --local --broker .tools/broker --duration 10s
.tools/brokerctl network sockets --local --broker .tools/broker --json
.tools/brokerctl host metrics --local --broker .tools/broker
```

The SDK and CLI must report unsupported or restricted capabilities explicitly. Polling watches observe sampled changes, not every process/socket lifecycle event. Process arguments may contain secrets and must not be collected by default. Running `.tools/broker --stdio` directly expects binary protocol on stdin/stdout; it is not an interactive shell command or JSON endpoint. Stderr is reserved for diagnostics. Windows uses `.exe` filenames and native paths.

### Remote development

A remote connection needs a verified SSH host key, supported authentication, a compatible broker artifact directory, and a trusted manifest. Prepare six-target development artifacts from a real Git commit with `VERSION=v0.1.0 make release`, then use the remote CLI surface:

```sh
.tools/brokerctl processes watch \
  --host user@example.test:22 \
  --key "$HOME/.ssh/id_ed25519" \
  --known-hosts "$HOME/.ssh/known_hosts" \
  --artifacts ./dist --manifest ./dist/manifest.json \
  --duration 10s
```

This is a usage example, not a claim that a real SSH deployment has passed. Do not disable host-key verification or upload an untrusted executable. SHA-256 proves integrity relative to the manifest, not publisher authenticity. Optional signature verification requires a separately trusted public key and a detached signature over exact manifest bytes; use the SDK's verified-manifest API when that trust policy is required. No signing keys or production artifacts ship in this repository.

Remote execution must use a private temporary directory, no PTY, no automatic elevation, and best-effort cleanup. Caching is opt-in. Cleanup cannot be guaranteed after power failure or forced termination. Linux/macOS/Windows binaries do not establish equal native capability coverage.

## Build and validation

```sh
make generate     # Docker: pinned protoc and Go plugin, no host protoc required
make test         # Native unit/platform tests
make integration  # Linux integration-tagged tests in a suitable environment
make race
make fuzz
make bench
VERSION=v0.1.0 make release
```

Release tooling builds Linux, macOS, and Windows on amd64/arm64 with `CGO_ENABLED=0`, then emits `manifest.json` and `SHA256SUMS` under ignored `dist/`. A failed target fails the release instead of claiming support. Release workflow creates a draft only. Native runtime tests, security review, benchmark evidence, and release-scope review are still required. Never commit binaries.

See [development](docs/development.md) for prerequisites, generation pins, CI limits, signatures, artifact metadata, and detailed check commands. No test or benchmark result is asserted here.

## Documentation

- [Architecture, inventory, dependencies, and transport tradeoffs](docs/architecture.md)
- [Wire protocol and compatibility](docs/protocol.md)
- [Probe contracts and extension boundaries](docs/probes.md)
- [Security and trust model](docs/security.md)
- [Platform support and limitations](docs/platform-support.md)
- [Performance methodology and recorded evidence](docs/performance.md)
- [Development and release workflow](docs/development.md)
- [Eleven-milestone acceptance ledger](docs/implementation-plan.md)

## License

[MIT](LICENSE). Repository visibility and release publication remain owner-controlled during development.
