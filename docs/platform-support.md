# Platform support

Native runtime evidence determines support. Cross-compilation is not acceptance. For the `v0.1.0` telemetry release, Go 1.27.4 native tests, platform conformance, and `go vet` passed Linux, Darwin, and Windows on both amd64 and arm64 in [final CI run 43601383019](https://github.com/omniviewdev/systems-broker/actions/runs/43601383019), source `d95dd64`. This uninstrumented run includes the inherited-overlapped-stream regressions and cold Windows ARM stock-cmdlet resolution fix. These hosted-runner results do not establish every kernel, OS release, privilege configuration, or SSH deployment path.

Build all platform artifacts with Go 1.27.4 or newer; CI and container builds pin Go 1.27.4. This security minimum does not establish native runtime support. See the [rooted-filesystem toolchain rationale](development.md#environment).

Linux uses procfs lifetime identity, pidfds for actions, route netlink, socket diagnostics, structured local accounts, and systemd D-Bus where available. eBPF requires explicit activation and native kernel permissions. Ordinary inspection does not require tracing. Polling may miss processes and sockets between samples.

Darwin uses native libproc/sysctl/Mach and native socket interfaces where accessible. Endpoint Security requires entitlements and is not advertised by a normal transient executable. Unavailable service-manager APIs and inaccessible process data report explicit limitations.

Windows uses native creation times, SID/token identity, host/network APIs, and read-only SCM inspection. Native local broker/CLI scenarios and real OpenSSH upload/launch/SDK/watch/executable cleanup passed on amd64 and arm64 in [final run 43601382987](https://github.com/omniviewdev/systems-broker/actions/runs/43601382987), source `d95dd64`; [retained evidence](evidence/windows-native-ssh-d95.json) includes complete owned fixture cleanup. The isolated fixture pins Microsoft's verified OpenSSH 10.4 preview on both architectures; built-in 9.5.6.4 left its disposable account profile loaded despite successful broker scenarios. See [fixture lifecycle and limits](testing.md#isolated-windows-native-and-ssh-target). ETW is not silently enabled.

The release matrix contains Linux, Darwin, and Windows on amd64/arm64. Architecture-specific runtime proof is separate from build availability. Inspect capability responses for actual permissions, namespace coverage, service-manager support, and native facilities. One available probe does not imply complete system coverage.

## Read-only filesystem follow-up

The filesystem domain is newer than `v0.1.0`. Source `30ede01` has native Linux arm64 and Darwin arm64 race-test evidence, an actual local CLI proof, and authenticated non-root Linux SSH coverage. It uses held native roots, nofollow traversal, lazy native-order pages, and independently authorized regular-file ranges. See the [filesystem contract](filesystem.md) and [source-pinned evidence](evidence/filesystem-readonly-arm64.json).

Windows filesystem code and native/live test executables cross-build for arm64; tagged golden lint passes. Native Windows execution remains unavailable, and the operator explicitly accepted **experimental, unverified Windows filesystem support** for this slice. Capability reasons disclose that status. No new filesystem acceptance is inferred for Windows or untested architectures from the older telemetry matrix.

Filesystem watches and edits remain unimplemented. Darwin regular-file checks preserve ordinary APFS compatibility but do not promise atomic regular-only opens under hostile device substitution. Native filesystem providers may block despite request cancellation; worker/descriptor ownership stays charged until actual completion.

## Native management follow-up

New package inventory and service control have a separate [Linux arm64 non-root SSH acceptance record](evidence/console-management-native-arm64.json). Default inventory uses the actual offline dpkg status database; other default package providers remain unsupported. Native service actions use Linux systemd's system D-Bus manager and require independent exact launch grants plus native permission.

The exercised fixture read 663 native package records over three pages, correlated an approved demo-unit restart to native `done`, distinguished native permission rejection from broker policy denial, and cleaned the remote session. Darwin and Windows do not gain native systemd control. Whole-module Windows arm64 static analysis passed; that is not new native runtime acceptance. Existing filesystem experimental limits remain unchanged.
