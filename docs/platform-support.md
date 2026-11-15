# Platform support

Native runtime evidence determines support. Cross-compilation is not acceptance. For the `v0.1.0` telemetry release, Go 1.27.4 native tests, platform conformance, and `go vet` passed Linux, Darwin, and Windows on both amd64 and arm64 in [final CI run 43601383019](https://github.com/omniviewdev/systems-broker/actions/runs/43601383019), source `d95dd64`. This uninstrumented run includes the inherited-overlapped-stream regressions and cold Windows ARM stock-cmdlet resolution fix. These hosted-runner results do not establish every kernel, OS release, privilege configuration, or SSH deployment path.

Build all platform artifacts with Go 1.27.4 or newer; CI and container builds pin Go 1.27.4. This security minimum does not establish native runtime support. See the [rooted-filesystem toolchain rationale](development.md#environment).

Linux uses procfs lifetime identity, pidfds for actions, route netlink, socket diagnostics, structured local accounts, and systemd D-Bus where available. eBPF requires explicit activation and native kernel permissions. Ordinary inspection does not require tracing. Polling may miss processes and sockets between samples.

Darwin uses native libproc/sysctl/Mach and native socket interfaces where accessible. Read-only launchd inspection uses the deprecated public ServiceManagement API through purego, with explicit incomplete-scope and unstable-dictionary limitations. Package inventory reads installed Homebrew metadata directly. Endpoint Security requires entitlements and is not advertised by a normal transient executable. Inaccessible process data and unavailable native facilities report explicit limitations.

Windows uses native creation times, SID/token identity, host/network APIs, and read-only SCM inspection. Native local broker/CLI scenarios and real OpenSSH upload/launch/SDK/watch/executable cleanup passed on amd64 and arm64 in [final run 43601382987](https://github.com/omniviewdev/systems-broker/actions/runs/43601382987), source `d95dd64`; [retained evidence](evidence/windows-native-ssh-d95.json) includes complete owned fixture cleanup. The isolated fixture pins Microsoft's verified OpenSSH 10.4 preview on both architectures; built-in 9.5.6.4 left its disposable account profile loaded despite successful broker scenarios. See [fixture lifecycle and limits](testing.md#isolated-windows-native-and-ssh-target). ETW is not silently enabled.

The release matrix contains Linux, Darwin, and Windows on amd64/arm64. Architecture-specific runtime proof is separate from build availability. Inspect capability responses for actual permissions, namespace coverage, service-manager support, and native facilities. One available probe does not imply complete system coverage.

## Read-only filesystem follow-up

The filesystem domain is newer than `v0.1.0`. Source `30ede01` has native Linux arm64 and Darwin arm64 race-test evidence, an actual local CLI proof, and authenticated non-root Linux SSH coverage. It uses held native roots, nofollow traversal, lazy native-order pages, and independently authorized regular-file ranges. See the [filesystem contract](filesystem.md) and [source-pinned evidence](evidence/filesystem-readonly-arm64.json).

Windows filesystem code and native/live test executables cross-build for arm64; tagged golden lint passes. Native Windows execution remains unavailable, and the operator explicitly accepted **experimental, unverified Windows filesystem support** for this slice. Capability reasons disclose that status. No new filesystem acceptance is inferred for Windows or untested architectures from the older telemetry matrix.

Filesystem watches and edits remain unimplemented. Darwin regular-file checks preserve ordinary APFS compatibility but do not promise atomic regular-only opens under hostile device substitution. Native filesystem providers may block despite request cancellation; worker/descriptor ownership stays charged until actual completion.

## Native management follow-up

New package inventory and service control have a separate [Linux arm64 non-root SSH acceptance record](evidence/console-management-native-arm64.json). That fixture's inventory used the actual local dpkg status database. Linux defaults to dpkg; Darwin now defaults to direct read-only Homebrew metadata. Other default package providers remain unsupported, and an explicitly configured offline dpkg file remains dpkg evidence on any supported file backend. Native service actions use Linux systemd's system D-Bus manager and require independent exact launch grants plus native permission.

The exercised fixture read 663 native package records over three pages, correlated an approved demo-unit restart to native `done`, distinguished native permission rejection from broker policy denial, and cleaned the remote session. Darwin and Windows do not gain native systemd control. Whole-module Windows arm64 static analysis passed; that is not new native runtime acceptance. Existing filesystem experimental limits remain unchanged.

## Current Darwin local inspection

The newer Darwin arm64 working tree has real local native smoke observations: launchd returned 1,033 jobs (465 `system`, 568 `user/501`), including 574 positive PIDs; Homebrew returned 426 installed formula kegs and 13 casks, totaling 439 records. These observations are separate from the source-pinned historical acceptance above. They do not establish a new hosted-CI result, Darwin amd64 execution, Windows acceptance, complete launchd visibility, or verified package payloads.

Service records now carry typed manager `scope` (field 10): systemd `system`, SCM `local`, and launchd `system` or `user/<uid>`. Caller-UID launchd scope is not an inferred GUI domain. Launchd reports absent/zero PID as unknown, not stopped; last-exit status is historical. Its native arrays can outlive caller cancellation, while one persistent probe retains its worker admission until cleanup. See [native service boundaries](identity-services.md#macos-launchd).

Homebrew reads local receipts and installed cask definitions without Ruby evaluation, subprocesses, network requests, elevation, update checks, or tap changes. It preserves every formula keg version/revision and uses separate prefix scopes. Casks keep token identity with the newest installed definition's raw version. See [package identity and bounds](packages.md). Neither provider supplies launchd control or package mutation. Single-fixture collection timings are not benchmarks; see [local profiling methodology](performance.md#current-local-profiling-method).
