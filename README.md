<p align="center">
  <img src="docs/assets/systems-broker.svg" width="460" alt="Systems Broker's smiling courier capsule carrying a typed-data parcel between two nodes." />
</p>

<h1 align="center">Systems Broker</h1>

<p align="center">
  <strong>Connect over SSH. Ask the OS directly. Bring typed answers home.</strong>
</p>

<p align="center">
  <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.27.4-00ADD8?style=flat-square" alt="Go 1.27.4 minimum build toolchain" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-7C6DAA?style=flat-square" alt="MIT license" /></a>
  <a href="docs/protocol.md"><img src="https://img.shields.io/badge/protocol-v1-397DA8?style=flat-square" alt="Wire protocol version 1" /></a>
  <a href="docs/implementation-plan.md"><img src="https://img.shields.io/badge/status-private%20draft-D99535?style=flat-square" alt="Private draft" /></a>
</p>

<p align="center">
  <a href="#why-it-exists">Why it exists</a> ·
  <a href="#how-it-works">How it works</a> ·
  <a href="#try-it-locally">Try it locally</a> ·
  <a href="#go-deeper">Go deeper</a>
</p>

Systems Broker gives Go applications a structured view of a host without installing a permanent agent. An SSH session launches a short-lived broker, native probes collect system data, and the SDK brings back typed records and live updates.

## Why it exists

SSH gets you onto a machine. It does not give your application a stable systems API.

Building a systems explorer, troubleshooting tool, or remote inventory view should not mean parsing tables from `ps`, guessing what a missing field means, or maintaining a background service on every host.

Systems Broker separates those jobs:

- **Inspect the host.** Query processes, sockets, host metrics, local identity, services, and installed package facts where native providers exist.
- **Browse explicitly granted roots.** Request native directory pages, link metadata, and separately authorized file ranges.
- **Control an exact systemd unit.** Separately grant named actions; native OS permission and fresh manager identity still apply.
- **Follow changes.** Start with a snapshot, then keep your application state current with observed deltas.
- **Embed the API.** Use the Go SDK in your application; `brokerctl` uses that same SDK.

It is **not a terminal emulator or an arbitrary command runner**. The broker speaks a binary systems protocol over stdin/stdout, not an interactive shell. Normal broker mode is a session process, not a daemon to install.

## How it works

```mermaid
flowchart LR
    subgraph Local["Your machine"]
        App["Your app or brokerctl"] <-->|"typed API"| SDK["Go SDK"]
    end
    subgraph Remote["Remote host"]
        Broker["Short-lived broker"] <-->|"native collection"| OS["Operating system APIs"]
    end
    SDK -->|"SSH: verify, deploy, launch"| Broker
    Broker -->|"Framed Protobuf over SSH stdio"| SDK
```

The SDK verifies the SSH host key, selects a compatible artifact from a manifest you trust, and launches it in a private temporary directory without a PTY. For inspection, the broker reads native OS interfaces and installed metadata rather than parsing human-facing command output.

Queries and watches share the connection. Ending the session stops the broker and triggers best-effort file cleanup; cleanup cannot survive every forced termination or host failure. Local mode skips SSH and launches the same broker as a child process.

### Snapshots first, then changes

A watch sends bounded snapshot chunks, then add/full-record update/remove deltas. Apply them by stable resource ID, not a PID or socket address alone. Updates carry complete records, so clients do not need a field-by-field patch engine.

Unavailable process metrics stay absent, not disguised as measured zero. Restricted visibility and polling limitations travel with the data.

Polling reports **observed changes**, not every event between samples. History stays bounded and in memory. A gap, expired history, or new broker instance requires a fresh snapshot rather than invented continuity. See [history and resume](docs/history.md).

### Why Protobuf and a small custom protocol?

SSH already provides an authenticated, encrypted byte stream. Protobuf gives it generated, typed records; a small framing layer lets queries and watches share one session with cancellation and flow control. No extra HTTP listener or second login is needed.

That choice also makes multiplexing and compatibility our responsibility—not a free performance win. The [architecture tradeoffs](docs/architecture.md#protocol-decision-and-alternatives) explain the choice; the [protocol reference](docs/protocol.md) defines the contract.

## Try it locally

From this checkout, use **Go 1.27.4** and keep the standalone module outside any neighboring Go workspace. This build minimum includes required rooted-filesystem security fixes; see the [toolchain rationale](docs/development.md#environment).

```sh
export GOWORK=off
mkdir -p .tools
go build -o .tools/broker ./cmd/broker
go build -o .tools/brokerctl ./cmd/brokerctl

.tools/brokerctl capabilities --local --broker .tools/broker --json
.tools/brokerctl processes list --local --broker .tools/broker
.tools/brokerctl processes watch --local --broker .tools/broker --duration 10s
```

Start with `capabilities`: availability depends on the OS, account permissions, and native facilities. Add `--json` for newline-delimited Protobuf JSON; filesystem commands return typed operation results rather than telemetry batches. On Windows, use `.exe` filenames and native paths.

Want another view? Try `host metrics` or `network sockets` in place of `processes list`. Running `broker --stdio` directly expects binary protocol input; use `brokerctl` for human-readable output.

### Browse only what you grant

No filesystem root is implicit. Grant a named directory when launching a session:

```sh
.tools/brokerctl filesystem list --local --broker .tools/broker \
  --fs-root "workspace=$PWD" --root workspace --limit 128

.tools/brokerctl filesystem read --local --broker .tools/broker \
  --fs-root "workspace=$PWD" --fs-read-content workspace \
  --root workspace --path go.mod --offset 0 --length 512
```

The first command grants names and metadata, not file contents. The second adds explicit content access. Directory pages stay lazy and in native order; they are live observations, not snapshots. File ranges are bounded binary bytes. No filesystem watches, edits, or arbitrary commands are hidden behind these operations. See the [filesystem contract and acceptance limits](docs/filesystem.md).

### Take it over SSH

Prepare development artifacts from a real Git checkout, then connect to a host whose SSH key you have already verified:

```sh
VERSION=v0.1.0 make release

.tools/brokerctl processes watch \
  --host user@example.test:22 \
  --key "$HOME/.ssh/id_ed25519" \
  --known-hosts "$HOME/.ssh/known_hosts" \
  --artifacts ./dist --manifest ./dist/manifest.json \
  --duration 10s
```

Use artifacts and a manifest from a source you trust. A checksum proves integrity against that manifest, not publisher identity. Omit `--key` to use an SSH agent. The [bootstrap guide](docs/bootstrap.md) covers deployment, artifact trust, caching, and cleanup; [development](docs/development.md) covers release prerequisites.

## Packages: three separate doors

| You want… | What happens |
| --- | --- |
| Installed facts | Read dpkg/APK/Homebrew metadata directly; no package commands or network work. |
| Available software | Explicitly refresh official Homebrew formula/cask HTTPS catalogs, then browse cached pages and search. |
| A formula update | Connect to an operator-started package owner, grant native roles separately, and approve an exact formula's disclosed effects. |

Nothing starts an owner or grants package roles by default—not even `--local`. Unknown native control profiles stay inspection-only, even with a matching digest. Casks remain information-only; dpkg/APK remain offline inventory providers.

Approval covers a **native current-policy effect envelope**, not a frozen dependency/version changeset. Read the [package-management guide](docs/package-management.md) before enabling execution. [Native public-catalog evidence](docs/evidence/package-catalogue-native.json) does not establish native upgrade or recovery acceptance; the [delivery ledger](docs/implementation-progress.md) tracks those gates.

## Small on purpose

The defaults keep a useful visit from becoming a permanent foothold:

- **No default listener, daemon installation, PTY, or automatic elevation.**
- **Read-only by default.** Typed process, systemd, and native package actions require independent explicit policy and OS permission. Package updates also require a separately started owner.
- **No arbitrary command API or environment collection.** Sensitive process enrichment, including arguments, is opt-in.
- **Bounded work and memory.** Queues, subscriptions, and history have limits. Restricted visibility and data loss must be explicit.

These are design boundaries, not a security certification. Read the [security model](docs/security.md) before deploying beyond a trusted development environment.

## Where it stands

**Private [`v0.1.0` draft](https://github.com/omniviewdev/systems-broker/releases).** Native tests pass Linux, macOS, and Windows across amd64/arm64. Real Linux and Windows SSH scenarios cover verified deployment, typed snapshots, live updates, and executable cleanup. Native systemd updates and privileged process/TCP tracing have recorded runtime evidence.

The draft includes six CGO-disabled broker binaries, an integrity manifest, and complete license/source packaging. Repeated clean builds matched all ten asset hashes; uploaded sizes and hashes were verified. GitHub billing blocked the hosted packaging runner, so the draft uses those locally verified builds—not a claimed hosted release pass.

See the [release acceptance plan](docs/implementation-plan.md), [current delivery ledger](docs/implementation-progress.md), [platform support](docs/platform-support.md), and [performance evidence](docs/performance.md) for tested conditions and limits. Cross-compilation alone is not platform support; a private draft is not a security certification.

The new read-only filesystem slice has its own acceptance gates. The `v0.1.0` native results above do **not** establish filesystem support; see [filesystem delivery status](docs/filesystem.md#scope-and-acceptance).

The newer inspection and service-control slices have their own scoped evidence. Launchd exposes typed manager scopes and caller-visible jobs; Homebrew inventory reads installed metadata without invoking Ruby or a package command. These observations do not establish acceptance for the separate native package owner. See [package inventory](docs/packages.md), [platform support](docs/platform-support.md), and [service control](docs/service-control.md).

The separate [Systems Console](https://github.com/omniviewdev/systems-console) consumes this SDK for interactive terminal navigation. Its local mode grants read-only Home browsing; Broker and SDK defaults do not acquire that frontend-specific authority. The shared transport now bounds outstanding frame delivery as well as bytes; [local profiling evidence](docs/evidence/local-darwin-performance.json) separates native collection, SDK reconstruction and synthetic drain comparisons.

## Go deeper

Keep this page for the big picture. Take the details where they belong:

| You want to… | Start here |
| --- | --- |
| Understand the design and tradeoffs | [Architecture](docs/architecture.md) |
| Build against the wire contract | [Protocol v1](docs/protocol.md) |
| Collect from local product interfaces without Go code | [Collection policies](docs/collection-policies.md) |
| Understand snapshots, gaps, and resume | [Transient history](docs/history.md) |
| Explore or add native probes | [Probe contracts and runtime](docs/probes.md) |
| Separate installed facts, public catalogs, and managed formula updates | [Package inventory](docs/packages.md) · [Package management](docs/package-management.md) |
| Connect to remote hosts safely | [SSH bootstrap](docs/bootstrap.md) · [Security model](docs/security.md) |
| Check coverage and measured costs | [Platform support](docs/platform-support.md) · [Performance](docs/performance.md) |
| Work on the project | [Development](docs/development.md) · [Strict lint policy](docs/linting.md) |
| See what remains before acceptance | [Implementation plan](docs/implementation-plan.md) |
| Explore filesystem, command, and package workflows | [Investigation and remediation roadmap](docs/investigation-roadmap.md) |
| Understand Broker, SDK, Console, IDE and fleet ownership | [Server-management architecture](docs/server-management-architecture.md) |
| Explore sourced administration and software-management improvements | [Webmin, Cockpit, packages, SBOM and agent catalogue](docs/research/README.md) |
| Plan native host-management expansion without frontend collectors | [Prioritized roadmap](docs/management-roadmap.md) · [Bounded implementation plans](docs/plans/README.md) |
| See which management-plan slices have shipped | [Implementation progress and acceptance](docs/implementation-progress.md) |

---

[MIT licensed Go code](LICENSE), with separately attributed dependencies and dual-licensed optional BPF sources. See [third-party notices](THIRD_PARTY_NOTICES.md). The courier is original SVG artwork.
