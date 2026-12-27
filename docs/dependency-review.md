# Dependency and upstream security review

Reviewed: 2026-11-14. Initial compatibility target: Go 1.26.11; active project and release target: **Go 1.27.4**, as requested.

This review captures the initial `go.mod`/`go.sum` snapshot, production imports, cached source for those exact versions, and primary upstream records. The baseline module declared `go 1.26.0`. Every direct dependency below had both module and `go.mod` checksum entries. Checksums establish content identity, not security approval.

The version table records concrete recommendations from the initial review. Integration applied all seven recommended direct-module versions. No runtime exploit was run for this review; scanner and native verification evidence are recorded separately by the integration owner. A source-level call into an affected API is not proof that an attacker can satisfy every exploit precondition.

## Required version decisions

Apply the recommended pins together. Security fixes are required for SSH, BTF parsing, D-Bus decoding, and native FFI. The gopsutil change addresses used native CPU accounting; the Protobuf change is a maintenance update, not an identified outstanding CVE fix.

| Direct module | Reviewed baseline | Minimum relevant fix | Recommended pin and declared Go minimum |
| --- | --- | --- | --- |
| `golang.org/x/crypto` | `v0.48.0` | `v0.56.0` covers all identified used SSH fixes; `v0.52.0` alone misses later channel deadlocks | [`v0.59.0`, Go 1.26.0](https://proxy.golang.org/golang.org/x/crypto/@v/v0.59.0.mod) |
| `golang.org/x/sys` | `v0.41.0` | `v0.44.0` fixes `windows.NewNTUnicodeString`; the minimum SSH choice already requires `v0.47.0` | [`v0.50.0`, Go 1.26.0](https://proxy.golang.org/golang.org/x/sys/@v/v0.50.0.mod) |
| `github.com/cilium/ebpf` | `v0.21.0` | `v0.22.0` | [`v0.22.0`, Go 1.25.0](https://proxy.golang.org/github.com/cilium/ebpf/@v/v0.22.0.mod) |
| `github.com/godbus/dbus/v5` | `v5.2.2` | `v5.2.3` fixes input-length allocations and a read-error panic | [`v5.2.4`, Go 1.20](https://proxy.golang.org/github.com/godbus/dbus/v5/@v/v5.2.4.mod) |
| `github.com/ebitengine/purego` | `v0.9.1` | `v0.10.1` fixes concurrent pointer returns; `v0.11.2` also fixes Darwin signal masking | [`v0.11.3`, Go 1.25.0](https://proxy.golang.org/github.com/ebitengine/purego/@v/v0.11.3.mod) |
| `github.com/shirou/gopsutil/v4` | `v4.26.1` | Windows per-CPU fixes start in `v4.26.4`; total-counter fixes and hardening land in `v4.26.7` | [`v4.26.10`, Go 1.26.0](https://proxy.golang.org/github.com/shirou/gopsutil/v4/@v/v4.26.10.mod) |
| `google.golang.org/protobuf` | `v1.36.11` | Baseline already exceeds the identified advisory fixes, `v1.29.1` and `v1.33.0` | [`v1.36.12`, Go 1.23](https://proxy.golang.org/google.golang.org/protobuf/@v/v1.36.12.mod) |
| `go.yaml.in/yaml/v3` | `v3.0.6`, for `pkg/sshsection` | The maintained successor of the archived `gopkg.in/yaml.v3`; it carries the `v3.0.0` fix for GO-2022-0603 (CVE-2022-28948) | [`v3.0.6`](https://proxy.golang.org/go.yaml.in/yaml/v3/@v/v3.0.6.mod) |

The latest versions were read from Go Proxy `@latest` JSON, not selected from memory: [crypto](https://proxy.golang.org/golang.org/x/crypto/@latest), [sys](https://proxy.golang.org/golang.org/x/sys/@latest), [ebpf](https://proxy.golang.org/github.com/cilium/ebpf/@latest), [godbus](https://proxy.golang.org/github.com/godbus/dbus/v5/@latest), [purego](https://proxy.golang.org/github.com/ebitengine/purego/@latest), [gopsutil](https://proxy.golang.org/github.com/shirou/gopsutil/v4/@latest), and [Protobuf](https://proxy.golang.org/google.golang.org/protobuf/@latest).

### Go compatibility is checked, not assumed

The smallest complete SSH security update, [`crypto v0.56.0`](https://proxy.golang.org/golang.org/x/crypto/@v/v0.56.0.mod), requires Go 1.26.0 and `sys v0.47.0`. The recommended `crypto v0.59.0` requires `sys v0.50.0`, `net v0.62.0`, `term v0.48.0`, and `text v0.44.0`. Do not pair it with a forced `sys v0.44.0` downgrade.

The recommended gopsutil version requires `purego v0.11.2`, `sys v0.48.0`, `go-sysconf v0.4.0`, `numcpus v0.12.0`, and `perfstat v0.0.0-20260805114148-88456608a4f6`. The direct purego and sys recommendations exceed those requirements. Do not independently promote the Plan 9 or AIX dependencies to their latest versions merely because they appear in the module graph.

Primary `.mod` files also confirm Go 1.26.0 floors for the relevant current companions: [net](https://proxy.golang.org/golang.org/x/net/@v/v0.62.0.mod), [term](https://proxy.golang.org/golang.org/x/term/@v/v0.48.0.mod), [text](https://proxy.golang.org/golang.org/x/text/@v/v0.44.0.mod), [sync](https://proxy.golang.org/golang.org/x/sync/@v/v0.25.0.mod), [tools](https://proxy.golang.org/golang.org/x/tools/@v/v0.52.0.mod), and [mod](https://proxy.golang.org/golang.org/x/mod/@v/v0.42.0.mod). These metadata checks support the Go 1.26.11 target; they do not establish API compatibility or successful builds across every target.

Pin release and CI builds to Go 1.27.4 and record the actual compiler used. A baseline language directive does not prove that a binary contains later security fixes. Two relevant rooted-filesystem records are:

- [GO-2026-4970 / CVE-2026-39822](https://vuln.go.dev/ID/GO-2026-4970.json): Unix `os.Root` symlink-plus-trailing-slash escape, including `OpenInRoot` and `Root.Open`; fixed in Go **1.26.5**. Rooted artifact opening reaches this API family. Whether current artifact-name constraints permit this exact trigger is a separate question; retain the compiler patch requirement.
- [GO-2026-6604 / CVE-2026-56857](https://vuln.go.dev/ID/GO-2026-6604.json): Windows `Root.Mkdir`/`MkdirAll` junction escape; fixed in Go **1.26.9**. This is not an `OpenInRoot` vulnerability merely because both use `os.Root`. No production call to the affected rooted-directory creation methods was established in this review.

Go 1.27.4 exceeds the corresponding 1.27 fixes: 1.27.0-rc.2 and 1.27.2. This is not an exhaustive standard-library clean bill.

## Production reachability

| Dependency | Used production path | Trust boundary and limits |
| --- | --- | --- |
| SSH | [`cmd/brokerctl/remote.go`](../cmd/brokerctl/remote.go): `knownhosts.New`, `ssh.ParsePrivateKey`, `agent.NewClient(...).Signers`; [`pkg/bootstrap/bootstrap.go`](../pkg/bootstrap/bootstrap.go): `ssh.NewClientConn`, sessions, channels | Remote SSH server and SSH-agent replies; known-hosts and key files. The broker is not an SSH server. Host-key verification does not make a compromised, legitimately trusted server harmless. |
| x/sys | Linux network/process/identity syscalls; Darwin sysctl/process/network calls; Windows native DLL, registry, process, identity and service APIs | Native operating-system data. The affected `NewNTUnicodeString` constructor was not found in broker production code, its inspected gopsutil dependency, or other x/sys implementation callers. Reading an `NTUnicodeString` result is not calling this constructor. |
| Protobuf | [`internal/protocol`](../internal/protocol): binary `proto.Unmarshal`/`UnmarshalOptions`; generated API/runtime code; [`cmd/brokerctl/output.go`](../cmd/brokerctl/output.go): `protojson.Marshal` | Broker protocol peers and CLI output. No production `protojson.Unmarshal` or `prototext` import was found. |
| YAML (`go.yaml.in/yaml/v3`) | [`pkg/sshsection`](../pkg/sshsection): `yaml.Unmarshal` and `Node.Decode` of one cluster's `ssh` section | A plugin's own configuration file, written by its user. The decoder refuses excessive aliasing; the section refuses unknown keys, merge keys and duplicates. Not reachable from the broker or its protocol. |
| godbus | [`internal/platform/services/bus_linux.go`](../internal/platform/services/bus_linux.go): `dbus.NewConn` over the fixed local system-bus socket | Local bus messages, not an arbitrary remote D-Bus endpoint. External authentication, a fixed socket, an 8 MiB frame cap, and collection budgets do not repair nested decoder length handling. |
| cilium/ebpf | Linux amd64/arm64 tracing: [`btf_linux.go`](../internal/platform/tracing/btf_linux.go) calls `btf.LoadSpec("/sys/kernel/btf/vmlinux")`; native loading also parses the embedded ELF object | Kernel/mount-provided BTF and shipped object bytes. Kernel BTF is capped at 64 MiB before loading. No remote protocol path supplying arbitrary BTF was identified. |
| purego | Darwin host/Mach/IOKit, portable libproc, and OpenDirectory bindings; also gopsutil's Darwin native helpers | FFI return values, callbacks, native object lifetimes, and runtime thread setup. Portable Darwin binds `errno` as `func() *int32`, reaching the typed-pointer return family discussed below. |
| gopsutil | Host `cpu`, `mem`, and `load` packages: Windows `cpu.TimesWithContext`, physical/swap memory, Linux/Darwin load averages; CPU types and clock constants also support native collectors | Native host counters. Linux CPU times and Darwin Mach CPU times have project-owned collectors. gopsutil `process`, `net`, `disk`, and `host` APIs are not automatically in scope just because this module is required. |

All seven direct dependencies have production imports. **No direct dependency removal is justified by this source review.**

## SSH findings at the reviewed crypto version

`crypto v0.48.0` predates the following fixes. Entries distinguish used code from exploit preconditions; no broker exploit was reproduced.

| Primary advisory | Fix | Reachability and effect |
| --- | --- | --- |
| [GO-2026-5013 / CVE-2026-46597](https://vuln.go.dev/ID/GO-2026-5013.json) | `v0.52.0` | AES-GCM packet arithmetic can panic. The database includes `NewClientConn` in affected symbols, although its description says server-side; client exploitability was not independently demonstrated. |
| [GO-2026-5016 / CVE-2026-39827](https://vuln.go.dev/ID/GO-2026-5016.json) | `v0.52.0` | Rejected channels leak connection state. This is not automatically server-only: the baseline SSH client's `handleChannelOpens` calls `Reject` for unknown incoming channel types. |
| [GO-2026-5017 / CVE-2026-39830](https://vuln.go.dev/ID/GO-2026-5017.json) | `v0.52.0` | Unsolicited global responses can deadlock the shared read loop; closing the connection does not release the blocked goroutine. `NewClientConn` and used session operations are listed. |
| [GO-2026-5018 / CVE-2026-39829](https://vuln.go.dev/ID/GO-2026-5018.json) | `v0.52.0` | Pathological RSA/DSA parameters cause excessive verification work. Key parsing, known-host parsing, and `NewClientConn` are affected API families used here. Byte limits do not replace cryptographic parameter limits. |
| [GO-2026-5021 / CVE-2026-42508](https://vuln.go.dev/ID/GO-2026-5021.json) | `v0.52.0` | `knownhosts` fails to apply `@revoked` to a certificate's CA `SignatureKey`. `knownhosts.New` directly installs this revocation callback. Exposure requires certificate/CA trust and revocation configuration, not merely a plain pinned host key. |
| [GO-2026-6354 / CVE-2026-78662](https://vuln.go.dev/ID/GO-2026-6354.json) and [GO-2026-6355 / CVE-2026-56855](https://vuln.go.dev/ID/GO-2026-6355.json) | `v0.56.0` | Crafted messages before or after channel establishment can deadlock the connection. Both advisories list `NewClientConn`. These make `v0.52.0` an insufficient final upgrade. |

Additional affected APIs require narrower conclusions:

- [GO-2026-5019](https://vuln.go.dev/ID/GO-2026-5019.json), fixed in `v0.52.0`, concerns missing FIDO/U2F user-presence enforcement. The record includes client/certificate-verification symbols, but actual use of the affected FIDO key types was not established.
- [GO-2026-5020](https://vuln.go.dev/ID/GO-2026-5020.json), fixed in `v0.52.0`, needs a single channel write larger than 4 GB. The channel write API is used, but normal bounded broker frames and streamed artifact transfer do not establish that trigger. The lower-level bootstrap `Connection.Write` delegates the caller's slice directly.
- Agent mutation/keyring constraints ([GO-2026-5005](https://vuln.go.dev/ID/GO-2026-5005.json), [GO-2026-5006](https://vuln.go.dev/ID/GO-2026-5006.json)), agent-serving key parsing ([GO-2026-5033](https://vuln.go.dev/ID/GO-2026-5033.json)), server authentication/certificate restrictions ([GO-2026-5014](https://vuln.go.dev/ID/GO-2026-5014.json), [GO-2026-5023](https://vuln.go.dev/ID/GO-2026-5023.json), [GO-2026-6303](https://vuln.go.dev/ID/GO-2026-6303.json)), and nil-authority `CertChecker` misuse ([GO-2026-5015](https://vuln.go.dev/ID/GO-2026-5015.json)) were not found as production behaviors. `agent.NewClient(...).Signers` is not `ServeAgent`, `Add`, or `NewKeyring`; `knownhosts.New` sets its host-authority callback.
- [GO-2026-5932](https://vuln.go.dev/ID/GO-2026-5932.json) declares the old OpenPGP package unmaintained and unsafe. No OpenPGP import was found. Its module-split fix marker is not a reason to introduce an OpenPGP replacement into this broker.

Historical records already fixed before `v0.48.0` include [Terrapin, `v0.17.0`](https://vuln.go.dev/ID/GO-2023-2402.json), [server authorization callback misuse, `v0.31.0`](https://vuln.go.dev/ID/GO-2024-3321.json), [key-exchange DoS, `v0.35.0`](https://vuln.go.dev/ID/GO-2025-3487.json), [agent-client panic, `v0.43.0`](https://vuln.go.dev/ID/GO-2025-4116.json), [server GSSAPI allocation, `v0.45.0`](https://vuln.go.dev/ID/GO-2025-4134.json), and [agent-serving constraints panic, `v0.45.0`](https://vuln.go.dev/ID/GO-2025-4135.json). Do not report those old ranges as outstanding baseline vulnerabilities.

## x/sys and cilium/ebpf

[GO-2026-5024 / CVE-2026-39824](https://vuln.go.dev/ID/GO-2026-5024.json) affects `windows.NewNTUnicodeString`: an oversized UTF-16 byte count overflows its 16-bit length, returning a truncated value instead of an error. The standalone fix is [`sys v0.44.0`, Go 1.25.0](https://proxy.golang.org/golang.org/x/sys/@v/v0.44.0.mod). The baseline module is in the affected range, but an actual constructor caller was not found in the inspected production paths. The required SSH upgrade raises sys beyond this fix anyway.

[GO-2026-6238 / CVE-2026-10722](https://vuln.go.dev/ID/GO-2026-6238.json) affects BTF parsing before `ebpf v0.22.0`, including the directly used `btf.LoadSpec`. A bounded file can still contain malformed internal length/count fields. The source of BTF here is the local kernel/mount rather than a protocol request, so this review does not establish a remote unauthenticated attack.

The [upstream v0.22.0 release](https://github.com/cilium/ebpf/releases/tag/v0.22.0) also fixes malformed BTF/ELF handling and Linux 7.1 BTF compatibility. It removes global kernel-BTF caching and `btf.FlushKernelSpec`, introducing an explicit cache API. Treat this as a deliberate pre-1.0 library update; preserve the project's bounded, explicit BTF ownership rather than adding a compatibility shim. Compilation and native tracing behavior were not checked here.

## Important fixes absent from Go advisory lookup

### godbus: upgrade at least to v5.2.3

The [v5.2.3 release](https://github.com/godbus/dbus/releases/tag/v5.2.3) contains two directly relevant decoder fixes:

- [PR 442](https://github.com/godbus/dbus/pull/442): input lengths caused allocations before the corresponding bytes arrived. Upstream documents a seven-byte string input allocating 4 GiB, oversized array preallocation, and eager message-body allocations. The fix reads large values incrementally and enforces the array limit.
- [PR 437](https://github.com/godbus/dbus/pull/437): `DecodeMessageWithFDs` called a panic-based padding helper outside the decoder's recovery scope. A read error could crash the process; the fix returns that error instead.

The broker uses `dbus.NewConn`, whose baseline implementation wraps `genericTransport`; `ReadMessage` calls `DecodeMessage`, then `DecodeMessageWithFDs`. Its custom transport bounds outer frame sizes, not nested string/array declarations that allocate before reading. Therefore the existing frame cap is not a substitute for upgrading. [INFERENCE] Malformed data from a compromised or faulty local bus/peer can reach these paths; exploitability through an ordinary unprivileged system-bus service was not demonstrated.

Recommend [v5.2.4](https://github.com/godbus/dbus/releases/tag/v5.2.4), which retains those fixes and corrects system-bus error handling. The minimum fix is v5.2.3, not an invented CVE version.

### purego: upgrade at least to v0.11.2 for the used native family

- [Upstream issue 451](https://github.com/ebitengine/purego/issues/451) explicitly reports `v0.9.0` and `v0.9.1` exchanging pointer return values between concurrent FFI callers. The report reproduced on Linux; it is not a broker Darwin reproduction. [The v0.10.1 fix](https://github.com/ebitengine/purego/compare/v0.10.0...v0.10.1) removes pooled syscall argument/result objects. The reviewed v0.9.1 source contains that pool and the typed-pointer return path; the broker's Darwin `errno` binding returns `*int32`. [INFERENCE] This is a relevant shared-code risk for concurrent Darwin FFI, not proof of an observed broker crash. [`v0.10.1` still declares Go 1.18](https://proxy.golang.org/github.com/ebitengine/purego/@v/v0.10.1.mod).
- [PR 553](https://github.com/ebitengine/purego/pull/553), released in [v0.11.2](https://github.com/ebitengine/purego/releases/tag/v0.11.2), fixes Linux signal-mask constants incorrectly used on Darwin/FreeBSD/NetBSD. The reviewed v0.9.1 fake-cgo source has those wrong constants. Upstream reproduced Darwin arm64 runtime crashes during CPU profiling with `CGO_ENABLED=0`. The broker's native calls make this runtime family relevant; profiling, thread churn, and build-mode preconditions still matter. [`v0.11.2` requires Go 1.25.0](https://proxy.golang.org/github.com/ebitengine/purego/@v/v0.11.2.mod).

Recommend [v0.11.3](https://github.com/ebitengine/purego/releases/tag/v0.11.3). Its additional Linux 386 stack-alignment fix is not claimed as an existing broker production exposure. No GO/CVE identifier is invented for these upstream bug fixes.

## gopsutil and Protobuf

The [gopsutil v4.26.4 release](https://github.com/shirou/gopsutil/releases/tag/v4.26.4) fixes Windows per-CPU statistics on multiple processor groups. [v4.26.7](https://github.com/shirou/gopsutil/releases/tag/v4.26.7) fixes and hardens Windows total-counter aggregation. These are relevant because the Windows host path uses `cpu.TimesWithContext`; they are native telemetry correctness fixes, not established security advisories.

Recommend [gopsutil v4.26.10](https://github.com/shirou/gopsutil/releases/tag/v4.26.10). Its Go 1.26.0 requirement was checked. Its release warning about a future Windows `disk.IOCounters` seconds-to-milliseconds change does not describe a current broker dependency call: broker disk collection is native, and no gopsutil disk import was found. Do not import environment/process collection APIs as part of this update.

For Protobuf, the two module entries found in the Go database were:

- [GO-2023-1631 / CVE-2023-24535](https://vuln.go.dev/ID/GO-2023-1631.json): invalid text-format parsing panic in `v1.29.0`, fixed in `v1.29.1`.
- [GO-2024-2611 / CVE-2024-24786](https://vuln.go.dev/ID/GO-2024-2611.json): `protojson.Unmarshal` infinite loop for particular invalid JSON/Any/DiscardUnknown cases, fixed in `v1.33.0`.

The reviewed `v1.36.11` is outside both affected ranges, and neither vulnerable input API was found in production. Binary `proto.UnmarshalOptions{DiscardUnknown:true}` is not the JSON API in the second advisory.

Recommend [Protobuf v1.36.12](https://github.com/protocolbuffers/protobuf-go/releases/tag/v1.36.12) for its maintained bug fixes, including JSON serialization and Go 1.26 descriptor/dead-code behavior. Its text-recursion and delimited-size fixes concern APIs not imported by this production code; do not mislabel those as demonstrated binary-protocol vulnerabilities. Keep generated code and the generator pin aligned when the module owner updates generation tooling.

## Checksum-only netlink modules and platform indirects

The initial `go.sum` included `jsimonetti/rtnetlink/v2 v2.0.1`, `mdlayher/netlink v1.7.2`, and `mdlayher/socket v0.5.1`. None was a direct requirement or a broker production import. The inspected ebpf v0.21.0 source imports rtnetlink in `link/netkit_test.go`, not its non-test Go sources. The broker's Linux network implementation uses its own bounded parser and `x/sys/unix` netlink calls.

Do not add these packages as direct dependencies or replace the native collector to make a checksum inventory look cleaner. Do not manually delete their checksums: dependency test/module graphs can legitimately retain them. Let module reconciliation remove only entries that become unnecessary.

Their maintained upstream releases were checked: [netlink v1.11.2](https://proxy.golang.org/github.com/mdlayher/netlink/@latest), [socket v0.8.0](https://proxy.golang.org/github.com/mdlayher/socket/@latest), and [rtnetlink/v2 v2.3.0](https://proxy.golang.org/github.com/jsimonetti/rtnetlink/v2/@latest). Their declared Go floors are respectively [1.25.0](https://proxy.golang.org/github.com/mdlayher/netlink/@v/v1.11.2.mod), [1.26.0](https://proxy.golang.org/github.com/mdlayher/socket/@v/v0.8.0.mod), and [1.26.0](https://proxy.golang.org/github.com/jsimonetti/rtnetlink/v2/@v/v2.3.0.mod). This is not a recommendation to promote unused production APIs. Netlink's v1.11.2 module retracts v1.10.0, v1.11.0, and v1.11.1 for receive panic, unaligned-message, and concurrent-send blocking regressions; those retractions do not identify the old v1.7.2 checksum as affected.

The initial indirect requirements also included `go-ole v1.2.6`, `wmi v1.2.4`, `go-sysconf v0.3.16`, `numcpus v0.11.0`, Plan 9 statistics, and AIX perfstat. These come from gopsutil's platform graph. Windows WMI/COM and Unix configuration helpers are not unused merely because this review ran on Darwin. Plan 9/AIX entries do not establish production support for those operating systems. Upstream [go-ole v1.3.0](https://proxy.golang.org/github.com/go-ole/go-ole/@latest) exists, while [wmi v1.2.4](https://proxy.golang.org/github.com/yusufpapurcu/wmi/@latest) is still the latest; no independent go-ole security patch requirement was established here.

## Client-only YAML for collection policies

Added 2026-12-27: [`go.yaml.in/yaml/v3 v3.0.6`](https://proxy.golang.org/go.yaml.in/yaml/v3/@v/v3.0.6.info), the YAML organization's maintained continuation of `gopkg.in/yaml.v3` ([source](https://github.com/yaml/go-yaml/tree/v3.0.6)). Its module declares Go 1.16 and retracts v3.0.0 and v3.0.1, which only carried the old import path. [`@latest`](https://proxy.golang.org/go.yaml.in/yaml/v3/@latest) is v3.0.6. The v4.0.0 major (2026-11-04) has a new API and was not chosen for a first dependency. An [OSV query](https://api.osv.dev/v1/query) for `go.yaml.in/yaml/v3` 3.0.6 returned no advisories; the `gopkg.in/yaml.v3` advisories GO-2022-0603 and GHSA-hp87-p4gw-j4gq were fixed before the fork.

Reachability: only [`pkg/policy/yamlload`](../pkg/policy/yamlload) imports it, used by `brokerctl policy` and by clients that load policy files. `go list -deps ./cmd/broker` does not contain it; the broker receives policies as Protobuf. Input is untrusted author text: the loader caps files at 1 MiB, rejects anchors, aliases, merge keys and explicit tags before conversion, and limits nesting and node count. Parser behavior on hostile input is covered by `FuzzPolicy`, not by an upstream guarantee.

## License constraints and BPF source policy

The direct-module license texts were checked at the recommended tags, not inferred from repository badges:

| Component | Terms and required handling |
| --- | --- |
| [cilium/ebpf](https://github.com/cilium/ebpf/blob/v0.22.0/LICENSE) | MIT; retain copyright and permission notice. |
| [purego](https://github.com/ebitengine/purego/blob/v0.11.3/LICENSE) | Apache-2.0; include license, preserve relevant notices, mark modified upstream files, and retain any applicable upstream NOTICE content. Patent and trademark provisions remain applicable. |
| [godbus](https://github.com/godbus/dbus/blob/v5.2.4/LICENSE) | BSD-2-Clause; retain source notices and reproduce copyright, conditions, and disclaimer with binary distributions. |
| [gopsutil](https://github.com/shirou/gopsutil/blob/v4.26.10/LICENSE), [crypto](https://github.com/golang/crypto/blob/v0.59.0/LICENSE), [sys](https://github.com/golang/sys/blob/v0.50.0/LICENSE), [Protobuf](https://github.com/protocolbuffers/protobuf-go/blob/v1.36.12/LICENSE) | BSD-3-Clause-style terms; reproduce notices/conditions/disclaimers and respect non-endorsement restrictions. Preserve gopsutil's additional Go Authors notice for `internal/common/binary.go`, not just its first copyright block. |
| Cached baseline netlink/rtnetlink/socket, go-ole, wmi, perfstat | MIT. An unused runtime checksum does not itself mean that module's code is distributed in the executable. |
| [go.yaml.in/yaml/v3](https://github.com/yaml/go-yaml/blob/v3.0.6/LICENSE) | MIT for files originally ported from libyaml and Apache-2.0 for the rest, per its LICENSE; retain both texts and its [NOTICE](https://github.com/yaml/go-yaml/blob/v3.0.6/NOTICE). Shipped in clients only. |
| Cached baseline go-sysconf and plan9stats; numcpus | go-sysconf and plan9stats use BSD-3-Clause; **numcpus uses Apache-2.0**, not BSD. Retain applicable transitive notices for shipped code. |

### Original BPF code: preserve a permissive choice without false relicensing

At the review baseline, `ebpf/lifecycle.bpf.c` and `ebpf/minimal.h` carried `GPL-2.0-only`, and the ELF license string was `GPL`. The root MIT license alone did not override those explicit markings.

The tracing author confirmed that both files were newly authored in this work, not copied from repository files, downloaded headers, or generated `vmlinux.h`. Kernel `exit.c` was consulted only for lifecycle semantics, with no pasted code. The author separately identified conventional libbpf-style `SEC`, `__uint`, and `__type` idioms reproduced from model knowledge; the author did not claim those exact idioms were novel. This creation record is provenance evidence, not a blanket legal conclusion.

Concrete integration proposal for code whose project contributors control the necessary rights:

1. Offer the original lifecycle implementation under `SPDX-License-Identifier: (MIT OR GPL-2.0-only)`.
2. Set the BPF ELF section value to `char LICENSE[] SEC("license") = "Dual MIT/GPL";`. Regenerate shipped objects and embedded assets so the actual ELF string matches the source decision.
3. For the minimal header's recognizable libbpf-style material, take the conservative attribution route: select libbpf's **BSD-2-Clause** alternative, retain its notice, and describe the combined header as `SPDX-License-Identifier: ((MIT OR GPL-2.0-only) AND BSD-2-Clause)`. This preserves the original-code MIT choice while retaining the permissive upstream conditions instead of claiming macro novelty.
4. Include `Copyright (c) 2015 The Libbpf Authors. All rights reserved.` and the full conditions/disclaimer from [libbpf's BSD-2-Clause text](https://raw.githubusercontent.com/libbpf/libbpf/master/LICENSE.BSD-2-Clause) with source and binary-distribution notices. The project MIT grant remains attributable to its own contributors. Include the GPL-2.0-only text when offering that alternative; do not present an SPDX expression as the license text itself.

Primary kernel evidence supports the technical license tag, not a blanket legal-compatibility claim. Both [Linux v5.15](https://raw.githubusercontent.com/torvalds/linux/v5.15/include/linux/license.h) and [current kernel source](https://raw.githubusercontent.com/torvalds/linux/master/include/linux/license.h) explicitly recognize `Dual MIT/GPL` in `license_is_gpl_compatible`. [`kernel/bpf/syscall.c`](https://github.com/torvalds/linux/blob/master/kernel/bpf/syscall.c) copies the supplied BPF license string and sets `prog->gpl_compatible` using that helper. [Kernel licensing rules](https://docs.kernel.org/process/license-rules.html) define `OR` as a choice and `AND` as cumulative conditions. [libbpf's helper header](https://raw.githubusercontent.com/libbpf/libbpf/master/src/bpf_helpers.h) offers LGPL/BSD alternatives, and its [root license](https://raw.githubusercontent.com/libbpf/libbpf/master/LICENSE) confirms the BSD alternative.

Kernel acceptance of a string is not permission to relicense third-party GPL-only code. The proposal applies to the reported original implementation and the explicitly selected permissive helper alternative; it does not assert universal Apache-2.0/GPL-2.0 compatibility or relicense kernel sources. No BPF source or license file was changed by this documentation-only review.

## Evidence limits

The [Go vulnerability module index](https://vuln.go.dev/index/modules.json) was checked for the named direct modules, checksum-only netlink modules, and the listed platform indirects. It contained the crypto/sys/Protobuf/ebpf records discussed above. No module entry was found for godbus, purego, gopsutil, the three netlink modules, go-ole, wmi, go-sysconf, numcpus, plan9stats, or perfstat. Public repository advisory listings were also empty for [godbus](https://api.github.com/repos/godbus/dbus/security-advisories?per_page=100), [purego](https://api.github.com/repos/ebitengine/purego/security-advisories?per_page=100), [gopsutil](https://api.github.com/repos/shirou/gopsutil/security-advisories?per_page=100), [Protobuf](https://api.github.com/repos/protocolbuffers/protobuf-go/security-advisories?per_page=100), [ebpf](https://api.github.com/repos/cilium/ebpf/security-advisories?per_page=100), [netlink](https://api.github.com/repos/mdlayher/netlink/security-advisories?per_page=100), [socket](https://api.github.com/repos/mdlayher/socket/security-advisories?per_page=100), and [rtnetlink](https://api.github.com/repos/jsimonetti/rtnetlink/security-advisories?per_page=100). Empty public listings do not exclude externally published advisories, unindexed fixes, or private reports; ebpf's Go advisory despite an empty repository listing illustrates this distinction.

The initial checksum file also contained `x/net v0.49.0`, which falls within later HTTP/2 and HTML advisory ranges, including [GO-2026-4918](https://vuln.go.dev/ID/GO-2026-4918.json) and [GO-2026-6860](https://vuln.go.dev/ID/GO-2026-6860.json). No broker production import of x/net was found, and the imported baseline SSH packages do not use those HTTP/2/HTML APIs. Treat these as graph/checksum findings, not demonstrated production reachability. The recommended crypto version already declares `net v0.62.0`, which includes the cited fixes.

Source inspection and upstream metadata cannot establish that every relevant vulnerability has been published, every transitive module is safe, a cross-target call graph is clean, or a particular exploit succeeds. The integration owner's final static security scan and target-specific verification must describe their actual results separately. Historical evidence produced with older module/toolchain versions remains historical evidence; this review does not retroactively validate it.
