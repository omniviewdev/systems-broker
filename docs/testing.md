# Testing

Set `GOWORK=off` for all Go commands. Use the pinned Go 1.27.4 toolchain. Test execution is a separate integration step; adding a harness or cross-compiling an executable does not prove runtime support. This document contains no claimed measurements or execution results.

## Unit, protocol, and race tests

From the module root:

```sh
GOWORK=off go test ./...
GOWORK=off go test -race ./...
```

The `integration` build tag keeps SSH and native lifecycle tests out of ordinary unit runs. Protocol tests belong beside the production framing and transport implementation. Collector parser fixtures do not replace native operating-system integration tests.

## Isolated Linux SSH target

Prerequisites: a running local Docker daemon, Go, Bash, OpenSSH client and `ssh-keygen`, and `shasum`. The image build needs access to Debian package repositories. No existing SSH agent, SSH configuration, credentials, or known-hosts file is used.

```sh
./tests/integration/run.sh -race
./tests/integration/run.sh -run TestSSHProcessSpawnReap -count=3
```

The runner:

1. Creates a mode-0700 temporary directory and a fresh Ed25519 client key.
2. Builds a Debian Linux image with OpenSSH and systemd support.
3. Builds a Linux broker and bounded workload helper for the image's actual architecture, plus a host-native broker for the local SDK test.
4. Starts SSH on a random **loopback-only** host port. Only the unprivileged `broker-test` account, UID 10001, can authenticate. Root, password login, PTYs, forwarding, and agent forwarding are disabled.
5. Generates a unique `/etc/machine-id` and fresh server host keys at container startup. The runner copies the public host key through the trusted Docker control plane and writes a dedicated pinned `known_hosts`. It does not use unauthenticated `ssh-keyscan` trust or disable host-key checking.
6. Supplies an integrity manifest for the freshly built artifact and runs real Go SDK integration tests over SSH exec stdio. The broker opens no listening socket; the SSH server is test infrastructure only.
7. Removes the container, generated image, private key, pinned host keys, executable artifacts, and temporary manifest on exit, including interrupt and termination signals. A forced kill or host crash cannot run the trap; remove abandoned Docker containers and temporary directories manually in that case.

Default resource bounds are 2 CPUs, 768 MiB, 2048 tasks, and 8192 file descriptors. Workloads retain at most 512 TCP pairs or 128 children, expire within five minutes, and stop on stdin EOF. Current stress tests retain 256 TCP pairs and 64 children while a single bounded worker creates/reaps processes and opens/closes connections. They use actual kernel processes and sockets, not fabricated telemetry.

### Real systemd mode

Use a disposable Docker host or disposable VM:

```sh
BROKER_TEST_SYSTEMD=1 ./tests/integration/run.sh -race
```

This explicitly starts `/sbin/init` as PID 1, starts the real system D-Bus and OpenSSH services, and checks the SDK's native systemd service listing. Startup failure is a test failure, not a silent fallback to a non-systemd environment.

**Security warning:** systemd mode uses `--privileged`, host cgroup namespace access, and a writable `/sys/fs/cgroup` mount. These grant broad access beyond the unprivileged SSH account. Do not use this mode on a sensitive or shared host. Docker Desktop and some restricted CI runtimes may not provide compatible cgroup semantics. The default mode does not request those privileges and instead verifies that missing systemd visibility has an explicit capability reason.

### Integration coverage

Tests use the public `pkg/client` SDK and the real broker executable. They cover:

- Local stdio handshake, typed native host data, watch cancellation, independent RPC survival, and closed-client rejection.
- Authenticated SSH bootstrap, executable transfer verification, repeated ephemeral deployment, and native Linux host data.
- Atomic snapshot boundaries and SDK `View` reconstruction from actual watch batches, using the server's 250 ms minimum polling interval.
- Stable process identity, observed process creation, default-denied process signaling, process reaping, watch deletion, and rejection of a dead identity.
- Abrupt SSH disconnection, stream termination, native PID disappearance, and reconnection with a new broker instance identity.
- Twelve launch/watch/close cycles, checking native process disappearance after each close.
- Eight concurrent subscribers receiving the same native process creation.
- Retained high socket/process counts during real churn, same-user socket ownership, and explicit partial-visibility metadata.
- Native systemd service state when enabled, or explicit restricted-container capability reporting otherwise.

Fresh watches do not send a source generation. Resume requests must retain the broker instance, source generation, and sequence from received batches together; an older source lifetime requires resynchronization even if its instance and sequence otherwise match. Integration watches currently start fresh, while SDK state benchmarks preserve the generation across snapshot markers, chunks, and deltas.

The suite does not claim that a container proves host eBPF permissions, arbitrary network namespace access, macOS runtime support, or Windows runtime support. Run native tests on each real platform before recording support.

### Existing SSH test hosts

Use a dedicated, disposable **Linux** account. Install a target-native broker and the workload helper. Supply pinned host keys out of band and an integrity manifest matching local bootstrap artifacts:

```sh
export BROKER_INTEGRATION=1
export BROKER_TEST_SSH_ADDR=127.0.0.1:2222
export BROKER_TEST_SSH_USER=broker-test
export BROKER_TEST_SSH_KEY=/private/test/id_ed25519
export BROKER_TEST_KNOWN_HOSTS=/private/test/known_hosts
export BROKER_TEST_REMOTE_BINARY=/home/broker-test/broker
export BROKER_TEST_REMOTE_WORKLOAD=/home/broker-test/workload
export BROKER_TEST_ARTIFACTS=/private/test/artifacts
export BROKER_TEST_MANIFEST=/private/test/manifest.json
export BROKER_TEST_SYSTEMD=1
GOWORK=off go test -tags=integration -race -count=1 -timeout=10m ./tests/integration
```

Set `BROKER_TEST_SYSTEMD=0` only for a target without the systemd system manager. `BROKER_TEST_LOCAL_BINARY` is optional outside the runner and must name a host-native broker executable. The test account must not be root. The workload helper only accepts bounded numeric controls; it is test infrastructure, not a broker remote-command API. Workload processes and retained sockets are intentionally created and destroyed, so never point this suite at a production account.

## Isolated Windows native and SSH target

`.github/workflows/windows-live.yml` runs `tests/windows/run.ps1` separately on
native Windows amd64 and arm64. The privileged harness refuses persistent or
self-hosted machines, emulated PowerShell, and a Go host architecture that does
not match the OS. Local conformance runs before real SSH bootstrap conformance.

```powershell
.\tests\windows\run.ps1 `
  -StatePath "$env:RUNNER_TEMP\systems-broker-windows-live-state.json" `
  -EvidenceDir "$env:RUNNER_TEMP\systems-broker-windows-live-evidence"
```

The fixture extracts Microsoft's official
[Win32-OpenSSH 10.4.0.0p1-Preview release](https://github.com/PowerShell/Win32-OpenSSH/releases/tag/10.4.0.0p1-Preview)
inside its private control directory on both architectures, without running an
installer or replacing the host's server. This preview includes the upstream
[profile-unload lifecycle fix](https://github.com/PowerShell/openssh-portable/pull/872);
the built-in 9.5.6.4 server left the disposable amd64 profile loaded in recorded
testing. Fixture use is not a recommendation to deploy a preview server in production.
The pinned archive SHA-256 values are from the
[official release asset metadata](https://api.github.com/repos/PowerShell/Win32-OpenSSH/releases/414280594/assets):

| Native architecture | Archive | SHA-256 |
| --- | --- | --- |
| amd64 | `OpenSSH-Win64.zip` | `b67ff8becd203502190ec42ac7787c24c2cd3325ed7700485fe7a1c83d2a7957` |
| arm64 | `OpenSSH-ARM64.zip` | `d2b1928225479fec9e0c938f527fdb5ed676446cca1bbcc5af84aca1f272842e` |

The archive digest must match before extraction. The server and key generator
must have the native PE architecture and a valid Microsoft Authenticode
signature before execution; absent or untrusted binaries fail closed. Updating
the pin requires updating both architecture digests and this documentation.

A demand-start SYSTEM task assigns its launcher to a private, named Windows job
before creating the daemon. Job membership is inherited from process creation,
breakaway is disabled, and the parent harness holds the sole kill-on-close job
handle. Its ACL permits only the creating runner, administrators, and SYSTEM.
The separate daemon has a private configuration, fresh host/client keys, and
exactly one `127.0.0.1` listener on an independently reserved port. The harness
verifies the actual listener, process identity, and SYSTEM owner. Only the
temporary nonadministrator account can authenticate using the fixture's
restricted key and pinned host key.

Portable binary directories are read/execute-only to the test account and
OpenSSH's virtual preauthentication group (`S-1-5-111-0`), including packaged
DLLs. That group receives only noninheriting traverse rights on the private
parent directories, never listing, file-read, or write access to control files.
Keys/configuration remain SYSTEM/admin-only; only the deployment directory is
writable by the test account. Windows capabilities, services, firewall rules,
and global shell configuration stay unchanged.

Normal cleanup first lets OpenSSH's authenticated monitors reap their children
and unload the disposable profile. A bounded CIM subscription observes `Loaded=false`;
it does not retry deletion, force-unload registry keys, or change system policy.
Cleanup then terminates the owned job and joins all remaining processes before
deleting the profile, account, keys, downloaded binaries, and directories. A failed
profile drain still triggers owned-process containment and remains a failure.
Failed process termination retains owned files instead of deleting mapped images;
failed profile deletion retains its account. Task/account identities are checked
before removal; no global service or guessed PID tree is killed. The workflow
always invokes `run.ps1 -CleanupOnly` with the same paths for bounded recovery.
Forced termination of an OpenSSH monitor can bypass its unload callback; recovery
cannot guarantee profile removal in that case and records the retained resource.

Retained diagnostics are limited to `sshd.log`, `ssh-diagnostics.json`, and
`cleanup-processes.json`, alongside native test JSON and the broker manifest.
They record actual server/shell configuration and cleanup state, not private
keys, passwords, or generated script contents. Shell diagnostics read
`DefaultShell`, `DefaultShellCommandOption`, and `DefaultShellEscapeArguments`
without registry writes. A bounded native helper echoes all 256 byte values
over SSH after conformance attempts and logs exact byte preservation as a
diagnostic, not a passing conformance assertion. Empty deployment inventories
emit an explicit JSON array; nonempty inventories retain their full checks.

Setup unavailability, skipped tests, and cleanup failures are not passing
evidence; adding this fixture does not itself establish either architecture's
SSH runtime acceptance.

## Repeatable benchmarks

Deterministic protobuf and SDK-state workloads require no SSH target:

```sh
./tests/benchmarks/run.sh /tmp/broker-benchmark-$(date -u +%Y%m%dT%H%M%SZ).txt
```

The recorder refuses to overwrite existing results and records timestamp, kernel, Go version, target/host architecture, CPU metadata, allocation counts, and five measured samples. Store the resulting raw output with the reference machine's hardware model, allocated memory/CPUs, power settings, and other workload conditions. Compare equivalent conditions, not cross-compiled targets or different container limits.

The process fixtures contain 100, 1000, and 10000 deterministic typed protobuf processes, including CPU counters and optional CPU-core utilization. CPU fixtures contain 8, 64, and 256 typed CPU records. Benchmarks measure protobuf marshal, reusable-buffer marshal, unmarshal, atomic snapshot reconstruction, production SDK delta application with 1%, 10%, and 100% updates, and copied/sorted SDK state reads. These fixtures are benchmark inputs only: they do not pretend that 10000 native processes were created or that a synthetic probe is supported. Production runtime delta generation is benchmarked beside the runtime implementation.

Actual SSH startup, transfer, native host round trips, and retained native process/socket enumeration use the same disposable target:

```sh
./tests/integration/run.sh -run '^$' -bench . -benchmem -count=5 -benchtime=1s 2>&1 | tee /tmp/broker-ssh-bench.txt
```

`BenchmarkSSHBootstrap` includes authentication, platform detection, an uncached verified upload, broker startup, handshake, and shutdown. `BenchmarkSSHNativeHostRoundTrip` includes actual collection and SSH transport, not just protocol latency. Native process/socket benchmarks report their observed initial record counts; they do not label those counts as exactly 100/1000/10000. Default benchmark contexts are bounded, so increase neither benchmark time nor workload lifetime without preserving cancellation and cleanup.

Do not fill reports with predicted numbers. No idle CPU/RSS, process-count capacity, eBPF throughput, platform support, or aspirational performance target is established until actual native execution produces saved evidence.

## Trust assumptions

The local Docker daemon and base-image/package supply chain are trusted. Docker control-plane access is already privileged. Client private keys stay on the host and exist only for the run. The integration manifest is generated from the freshly built binary and deliberately unsigned: its SHA-256 checks test transfer integrity, **not release provenance**. Production signed-manifest and host-key policy must remain enabled independently. SSH authentication never grants broker action authorization; the default-denied process-action test checks that boundary.
