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
  <a href="docs/releases/v0.2.0.md"><img src="https://img.shields.io/badge/release-v0.2.0-D99535?style=flat-square" alt="Release v0.2.0" /></a>
</p>

<p align="center">
  <a href="#why-it-exists">Why it exists</a> ·
  <a href="#what-it-reads">What it reads</a> ·
  <a href="#try-it-locally">Try it locally</a> ·
  <a href="#use-it-from-go">Use it from Go</a> ·
  <a href="#where-it-stands">Where it stands</a> ·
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

## What it reads

Each probe reads a native interface: procfs, sysfs, netlink, D-Bus, libproc, Mach, IOKit, or Windows APIs. One probe runs a tool: native logs, which you must grant, run `journalctl` on Linux or `log` on macOS with fixed arguments and read their JSON output. A probe that cannot read its source reports that in its capability, and a missing value is sent as absent, not as zero.

| Area | What you get | Platforms |
| --- | --- | --- |
| Processes | Lifetime-aware process list and watch; CPU and memory; arguments and other sensitive fields only when requested | Linux, macOS, Windows |
| Host | CPU counters, memory, swap, boot time, mounts and filesystem usage, disk counters; load averages on Linux and macOS | Linux, macOS, Windows |
| Memory detail and clock | Page cache, slab, dirty pages, huge pages, commit; OOM kills, faults and reclaim; memory, I/O and IRQ pressure; kernel clock sync state and error | Linux |
| Control groups | cgroup v2 CPU, memory, swap, PIDs, I/O and pressure for groups below roots you name; the broker never writes a cgroup file | Linux |
| ZFS | ARC size, hit and miss counters, and the evictable size that `MemAvailable` leaves out; the state of each imported pool; from kstats only, without `zpool` or `zfs` | Linux |
| Sensors | hwmon temperatures, fans, voltages, power and current, with limits and alarms; each chip has its own worker, and chips other than the CPU are read at most once per 30 s. Reading an NVMe temperature makes the kernel send an admin command to the drive, and a GPU driver can ask its device; drivetemp values are never read, so a sleeping disk stays asleep | Linux |
| Drives and shelves | Block topology, drive identity (WWN, serial), enclosures and slots from sysfs. Passive by default: no command goes to any device. Read-only SES enclosure queries need a second grant | Linux, with `--allow-drive-topology` |
| Network | Interfaces, addresses, counters and sockets on all three; on Linux also links with carrier, carrier changes, bonds, bridges and VLANs, routes and neighbors | Linux, macOS, Windows |
| Identity and services | Local users, groups and the broker's credentials; systemd units, launchd jobs and Windows services, read-only unless you grant exact systemd unit actions | Linux, macOS, Windows |
| Logs | Journal or unified-log sources, bounded history and live messages, as the broker's account may read them. Messages can contain secrets. Off unless you grant `--allow-logs` | Linux, macOS |
| Packages | Installed dpkg, APK and Homebrew facts, read from their databases without running a package tool | Linux, macOS |
| Files | Directory pages and byte ranges below roots you grant | Linux, macOS; Windows experimental |
| Collection policies | Records from local product interfaces, such as a Ceph admin socket or Proxmox status files, described in a YAML rule file instead of Go code. The broker reads only sources its launch grant names | Linux |

See [probes](docs/probes.md), [metrics](docs/metrics.md), [networking](docs/networking.md), [identity and services](docs/identity-services.md) and [collection policies](docs/collection-policies.md) for sources, units and limits.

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

Queries and watches share the connection. Ending the session stops the broker and triggers best-effort file cleanup; cleanup cannot survive every forced termination or host failure. With `ssh.broker.keep_broker: true` (off by default, Linux nodes only) one copy of the broker and a small reference file stay in `$HOME/.systems-broker-kept-v1` on the node, so that the next start does not upload it again; no process, service or timer stays. With the option off this start leaves nothing and does not look at the kept directory at all; a copy kept earlier stays until you remove it (`CheckKept` finds it, `RemoveKept` removes it). Local mode skips SSH and launches the same broker as a child process.

### Snapshots first, then changes

A watch sends bounded snapshot chunks, then add/full-record update/remove deltas. Apply them by stable resource ID, not a PID or socket address alone. Updates carry complete records, so clients do not need a field-by-field patch engine.

Unavailable process metrics stay absent, not disguised as measured zero. Restricted visibility and polling limitations travel with the data.

Polling reports **observed changes**, not every event between samples. History stays bounded and in memory. A gap, expired history, or new broker instance requires a fresh snapshot rather than invented continuity. See [history and resume](docs/history.md).

### Why Protobuf and a small custom protocol?

SSH already provides an authenticated, encrypted byte stream. Protobuf gives it generated, typed records; a small framing layer lets queries and watches share one session with cancellation and flow control. No extra HTTP listener or second login is needed.

That choice also makes multiplexing and compatibility our responsibility—not a free performance win. The [architecture tradeoffs](docs/architecture.md#protocol-decision-and-alternatives) explain the choice; the [protocol reference](docs/protocol.md) defines the contract.

## Try it locally

Releases contain only the broker, so build `brokerctl` from source. Use **Go 1.27.4** and keep the standalone module outside any neighboring Go workspace. This build minimum includes required rooted-filesystem security fixes; see the [toolchain rationale](docs/development.md#environment).

```sh
git clone https://github.com/omniviewdev/systems-broker.git
cd systems-broker
export GOWORK=off
mkdir -p .tools
go build -o .tools/broker ./cmd/broker
go build -o .tools/brokerctl ./cmd/brokerctl

.tools/brokerctl capabilities --local --broker .tools/broker
.tools/brokerctl processes list --local --broker .tools/broker
.tools/brokerctl processes watch --local --broker .tools/broker --duration 10s
```

Start with `capabilities`: availability depends on the OS, account permissions, and native facilities. Add `--json` for newline-delimited Protobuf JSON; filesystem commands return typed operation results rather than telemetry batches. On Windows, use `.exe` filenames and native paths.

Want another view? Try `host metrics`, `network interfaces` or `network sockets` in place of `processes list`. On Linux, also try:

```sh
.tools/brokerctl host sensors --local --broker .tools/broker
.tools/brokerctl host zfs --local --broker .tools/broker
.tools/brokerctl cgroups list --local --broker .tools/broker \
  --root system.slice --depth 1 --max-groups 64 --fields cpu,memory,pressure
.tools/brokerctl host drives --local --broker .tools/broker --allow-drive-topology
```

`brokerctl --help` lists every command. Running `broker --stdio` directly expects binary protocol input; use `brokerctl` for human-readable output.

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

### Collect with a rule file

A [collection policy](docs/collection-policies.md) turns a local product interface into typed records. Validate and test one offline, without a broker:

```sh
.tools/brokerctl policy validate examples/policies/pve-cluster/policy.yaml
.tools/brokerctl policy test examples/policies/pve-cluster/policy.yaml \
  --fixtures examples/policies/pve-cluster/fixtures \
  --golden examples/policies/pve-cluster/golden.json
```

`policy run` loads a policy into a broker for one session. The broker reads only the sources that its launch grant (`--collection-grants`) names; without a grant, policies validate but read nothing.

### Take it over SSH

Build the release artifacts from a Git checkout (this also needs Git, `jq`, and `sha256sum` or `shasum`), then connect to a host whose SSH key you have already verified:

```sh
VERSION=dev make release

.tools/brokerctl processes watch \
  --host user@example.test:22 \
  --key "$HOME/.ssh/id_ed25519" \
  --known-hosts "$HOME/.ssh/known_hosts" \
  --artifacts ./dist --manifest ./dist/manifest.json \
  --duration 10s
```

The SDK uploads the artifact that matches the remote OS and architecture, checks its size and SHA-256 against the manifest, and runs it. Use artifacts and a manifest from a source you trust. A checksum proves integrity against that manifest, not publisher identity. `brokerctl` does not check a manifest signature; a program does that with `bootstrap.ParseReleaseManifest` and `RequireReleaseSignature`, as [releasing](docs/releasing.md#signatures-and-the-release-key) describes. Omit `--key` to use an SSH agent. The [bootstrap guide](docs/bootstrap.md) covers deployment, artifact trust, caching, and cleanup; [development](docs/development.md) covers release prerequisites.

## Use it from Go

The module is `github.com/omniviewdev/systems-broker`:

```sh
go get github.com/omniviewdev/systems-broker@v0.2.0
```

`client.Local` starts a broker executable as a child process. `client.Remote` does the same over SSH with [`bootstrap.Options`](docs/bootstrap.md): host-key check, artifact selection, upload, and launch. Both return the same `*client.Client`.

```go
broker, err := client.Local(ctx, ".tools/broker", &client.LocalOptions{})
if err != nil {
	return err
}
defer broker.Close()

batch, err := broker.HostMetrics(ctx)
if err != nil {
	return err
}
for _, record := range batch.GetRecords() {
	host := record.GetHost()
	fmt.Println(host.GetHostname(), host.GetMemoryAvailableBytes())
}
```

Every grant in `LocalOptions` and `bootstrap.Options` is off by default: `FilesystemRoots`, `ServiceGrants`, `PackageManagement`, `AllowProcessControl`, `AllowProcessDetail`, `AllowProcessInventory`, `AllowProcessIcons`, `AllowServiceProcesses`, `AllowLogs`, `AllowDeviceDetails`, `AllowDriveTopology`, `AllowEnclosureQueries` and `CollectionGrants`. `Client.Call` and `Client.Watch` take any typed request; the [protocol reference](docs/protocol.md) lists probes and fields. `pkg/observation` derives rates for node health, control groups and ZFS from two samples.

The module also holds SSH client packages that a program can use without the broker: `pkg/sshtarget`, `pkg/sshconfig` (a bounded subset of OpenSSH configuration), `pkg/sshauth` (keys, agent, certificates and strict known-hosts checks), `pkg/sshroute` (jump hosts), `pkg/sshshell` (a terminal on a shared connection), and `pkg/sshsection` with `pkg/sshaccess` (one shared SSH connection per cluster node). On top of them, `pkg/nodebroker` runs one broker per cluster node on that connection. `bootstrap.NewSSHTransport` runs the broker on a connection the program already owns. See [SSH client packages](docs/bootstrap.md#ssh-client-packages) and [SSH access to cluster nodes](docs/ssh-access.md).

## Packages: three separate doors

| You want… | What happens |
| --- | --- |
| Installed facts | Read dpkg/APK/Homebrew metadata directly; no package commands or network work. |
| Available software | Explicitly refresh official Homebrew formula/cask HTTPS catalogs, then browse cached pages and search. |
| A formula update | Connect to an operator-started package owner, grant native roles separately, and approve an exact formula's disclosed effects. |

Nothing starts an owner or grants package roles by default—not even `--local`. Unknown native control profiles stay inspection-only, even with a matching digest. Casks remain information-only; dpkg/APK remain offline inventory providers.

Approval covers a **native current-policy effect envelope**, not a frozen dependency/version changeset. Read the [package-management guide](docs/package-management.md) before enabling execution. [Native public-catalog evidence](docs/evidence/package-catalogue-native.json) does not establish native upgrade or recovery acceptance; the [delivery ledger](docs/implementation-progress.md) tracks those gates.

## Small on purpose

The defaults keep a useful visit from becoming a permanent foothold. The broker never:

- **opens a network listener, installs a daemon, allocates a PTY, or raises its privileges.** A package owner that you start separately listens on a Unix socket that you name;
- **runs arbitrary commands.** It runs a tool for its data in two granted cases only: native logs (`--allow-logs`) run `journalctl` or `log` and parse their JSON output, and a package owner that you start separately runs Homebrew for update queries and upgrades;
- **collects environment variables or authentication secrets** such as passwords and private keys. Log messages, which need their own grant, can contain secrets;
- **writes to the host** unless you grant a typed action: process signals, exact systemd unit actions, and package updates through a separately started owner each need their own grant and native OS permission;
- **sends a command to a drive or enclosure for drive topology** unless you grant enclosure queries. The sensors probe is the exception: reading an NVMe temperature makes the kernel send an admin command to the drive, and a GPU driver can ask its device, at most once per 30 s.

Sensitive process fields, including arguments, are opt-in. Queues, subscriptions, and history have limits; restricted visibility and data loss are explicit.

## Where it stands

**`v0.2.0` is the first public release.** Its [release notes](docs/releases/v0.2.0.md) say what it reads, what was tested, its limits, and how to verify a download. `v0.1.0` was an unpublished draft with no users. Expect the API to change before 1.0.

Hosted CI runs native tests and `go vet` on Linux, macOS and Windows, each on amd64 and arm64, for every push and pull request. It also runs Linux integration tests with a real SSH server, the race detector, fuzzing, lint on three systems, and a build of Systems Console against this broker. Pushes also run real Windows SSH and native systemd tests. The release workflow builds a release only after all of them have passed on the tagged commit; the [release notes](docs/releases/v0.2.0.md) list what was not tested.

Earlier native results cover the `v0.1.0` telemetry on all six targets, real Linux and Windows SSH deployment and cleanup, native systemd updates, and privileged process and TCP tracing. Most newer probes (control groups, memory detail, ZFS, sensors, drives, links, collection policies) are Linux only; on other systems their capabilities say so. Windows file browsing is experimental: hosted tests run it on Windows amd64 and arm64, but it has not been used on a normal desktop yet. Cross-compilation alone is not platform support. See [platform support](docs/platform-support.md), [performance](docs/performance.md) and the [delivery ledger](docs/implementation-progress.md) for tested conditions and limits.

The separate [Systems Console](https://github.com/omniviewdev/systems-console) is a terminal UI built on this SDK.

## Security

The broker runs as the SSH account that started it; OS permissions stay the upper bound. `brokerctl` and `pkg/sshauth` refuse unknown or changed host keys. `pkg/bootstrap` requires a host-key callback but accepts whatever that callback accepts, so pass one from `pkg/sshauth` or `knownhosts.New`, never `ssh.InsecureIgnoreHostKey`. Over SSH, the deployment checks the artifact's size and SHA-256 against the manifest on the target before it runs it; local mode runs the executable you name without a check. Each grant goes to the broker at launch, and no request can widen it. These are design boundaries, not an audit: no external security review has taken place. Read the [security model](docs/security.md) before you deploy beyond a trusted environment.

Each release signs `manifest.json` and `SHA256SUMS` with an Ed25519 key whose public part is [`pkg/bootstrap/release.pub.pem`](pkg/bootstrap/release.pub.pem), key id `6ce5a0b8cce345f8fd8a09cba963228ab1f73b1833a457f2dfda0fbcf2439cfa`; [releasing](docs/releasing.md#signatures-and-the-release-key) shows how to check a download.

To report a vulnerability, use GitHub's [private vulnerability reporting](https://github.com/omniviewdev/systems-broker/security/advisories/new) for this repository. Do not open a public issue, and do not post secrets or exploit details in public. See the [security policy](SECURITY.md).

## Go deeper

Keep this page for the big picture. Take the details where they belong:

| You want to… | Start here |
| --- | --- |
| Understand the design and tradeoffs | [Architecture](docs/architecture.md) |
| Build against the wire contract | [Protocol v1](docs/protocol.md) |
| Collect from local product interfaces without Go code | [Collection policies](docs/collection-policies.md) |
| Understand snapshots, gaps, and resume | [Transient history](docs/history.md) |
| Explore or add native probes | [Probe contracts and runtime](docs/probes.md) · [Metrics, control groups, ZFS, sensors and drives](docs/metrics.md) |
| Separate installed facts, public catalogs, and managed formula updates | [Package inventory](docs/packages.md) · [Package management](docs/package-management.md) |
| Connect to remote hosts safely | [SSH bootstrap](docs/bootstrap.md) · [SSH access to cluster nodes](docs/ssh-access.md) · [Security model](docs/security.md) |
| Check coverage and measured costs | [Platform support](docs/platform-support.md) · [Performance](docs/performance.md) |
| Work on the project | [Development](docs/development.md) · [Testing](docs/testing.md) · [Strict lint policy](docs/linting.md) |
| See the history of the first acceptance | [Implementation plan](docs/implementation-plan.md) |
| Explore filesystem, command, and package workflows | [Investigation and remediation roadmap](docs/investigation-roadmap.md) |
| Understand Broker, SDK, Console, IDE and fleet ownership | [Server-management architecture](docs/server-management-architecture.md) |
| Explore sourced administration and software-management improvements | [Webmin, Cockpit, packages, SBOM and agent catalogue](docs/research/README.md) |
| Plan native host-management expansion without frontend collectors | [Prioritized roadmap](docs/management-roadmap.md) · [Bounded implementation plans](docs/plans/README.md) |
| See which management-plan slices have shipped | [Implementation progress and acceptance](docs/implementation-progress.md) |

## License

[MIT licensed Go code](LICENSE), with separately attributed dependencies and dual-licensed optional BPF sources. See [third-party notices](THIRD_PARTY_NOTICES.md). The courier is original SVG artwork.
