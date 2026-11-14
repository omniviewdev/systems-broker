# Platform support

Native runtime evidence determines support. Cross-compilation is not acceptance. Linux amd64/arm64 are reference targets. The development environment provides Darwin arm64 and Docker Linux arm64. The implementation plan and final evidence report record actual verification separately from implemented code.

Build all platform artifacts with Go 1.27.4 or newer; CI and container builds pin Go 1.27.4. This security minimum does not establish native runtime support. See the [rooted-filesystem toolchain rationale](development.md#environment).

Linux uses procfs lifetime identity, pidfds for actions, route netlink, socket diagnostics, structured local accounts, and systemd D-Bus where available. eBPF requires explicit activation and native kernel permissions. Ordinary inspection does not require tracing. Polling may miss processes and sockets between samples.

Darwin uses native libproc/sysctl/Mach and native socket interfaces where accessible. Endpoint Security requires entitlements and is not advertised by a normal transient executable. Unavailable service-manager APIs and inaccessible process data report explicit limitations.

Windows uses native creation times, SID/token identity, and host/network APIs. Windows OpenSSH discovery and running-executable cleanup differ from POSIX. No Windows runtime has yet been located; Windows runtime claims remain unverified. ETW is not silently enabled.

The release matrix contains Linux, Darwin, and Windows on amd64/arm64. Architecture-specific runtime proof is separate from build availability. Inspect capability responses for actual permissions, namespace coverage, service-manager support, and native facilities. One available probe does not imply complete system coverage.
