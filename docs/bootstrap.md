# Owner-authorized exec bootstrap

`pkg/bootstrap` deploys a verified release artifact over owner-authorized exec and returns its binary stdin/stdout transport. SSH and resource-provider exec use the same staging, integrity, and cleanup path. Bootstrap runs only its fixed discovery and deployment operations; it launches the broker with `--stdio`. It does not request a PTY, require target network access, open a listener, install a service, or elevate privileges. The protocol client is separate.

## Owner-supplied targets

Use `ConnectExec` with `ExecOptions.Open` to open an owned transport for one authorized resource instance. The backend owner selects the instance and OS identity, authenticates the provider, and checks that each exec targets the same instance. A reused pod name, node name, or container name is not a lifetime fence. `OwnerID` scopes stale reconciliation; it is not proof of target identity and must not contain a secret.

An exec adapter must preserve the generated argument vector, separate binary stdout and stderr, support streaming stdin concurrently with output, and send stdout-safe stdin EOF. Never use TTY mode or combine output streams. `Open` and `Start` take contexts for those operations only. An active session outlives the start context, and closing the transport must interrupt pending start, read, write, and wait operations without waiting for the remote process. The disconnect must send stdin EOF or terminate the owned remote exec. `Wait` reports exit or disconnection without discarding unread stdout.

Set `ExpectedOS` and `ExpectedArch` when the lease pins the target platform. A mismatch fails before upload. Use a trusted release key and `RequireSignature: true` for managed targets. Keep the provider client, credentials, exec handles, and arbitrary command access inside the backend owner. `Error` and `Stderr` can contain remote or provider messages; expose only renderer-safe status information.

Exec access does not imply host observation. Collectors see only the target identity, namespaces, mounts, and interfaces available to the launched process. For example, a container exec does not automatically gain access to node processes. Check broker-advertised capabilities and refuse deployment if the owner cannot provide the required binary streams, verified target identity, or staging prerequisites. Bootstrap never falls back to SSH or local data for such a target.

## SSH authentication and trust

`Connect` is the existing SSH convenience entry point. `OpenSSH` can also be supplied through `ExecOptions.Open` when a caller needs the generic path with platform pins.

The caller supplies `Options.SSHConfig`. Both `User` and `HostKeyCallback` are required. Use `golang.org/x/crypto/ssh/knownhosts.New` or a pinned host-key callback. The library cannot determine whether a caller-supplied callback actually checks trust; do not use `ssh.InsecureIgnoreHostKey` in production.

Authentication stays inside `x/crypto/ssh`. Populate `SSHConfig.Auth` with `ssh.PublicKeys(signer)`, `ssh.PublicKeysCallback(agentClient.Signers)`, `ssh.Password(password)`, or another supported method. Private-key parsing, encrypted-key passphrases, agent socket selection, passwords, known-hosts enrollment, and credential lifetime remain caller responsibilities. Bootstrap does not read credential environment variables or forward an SSH agent to the server.

```go
hostKeyCallback, err := knownhosts.New(knownHostsPath)
if err != nil {
    return err
}
manifestData, err := os.ReadFile(manifestPath)
if err != nil {
    return err
}
manifest, err := bootstrap.ParseManifest(manifestData, nil, nil)
if err != nil {
    return err
}
remote, err := bootstrap.Connect(ctx, &bootstrap.Options{
    Address: "server.example:22",
    SSHConfig: &ssh.ClientConfig{
        User: "observer",
        Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
        HostKeyCallback: hostKeyCallback,
    },
    Manifest: manifest,
    ArtifactDir: artifactDirectory,
})
if err != nil {
    return err
}
defer remote.Close()
// Pass remote to the independent binary-protocol client.
```

For an agent, dial the caller-selected agent socket with a context-aware local dialer, construct `agent.NewClient(socket)`, and use `ssh.PublicKeysCallback(client.Signers)`. Close the socket when no longer needed. Password and signer authentication require no bootstrap-specific credential wrapper.

`Address` must include a port, including brackets for IPv6. `DialContext` can replace the default TCP dialer for caller-owned proxy routing. A custom dialer must honor its context. `SSHConfig.Timeout` bounds default TCP dialing; the bootstrap context also bounds SSH negotiation and deployment. The context passed to `Connect` remains the lifetime context after `Connect` returns. Use a session-lifetime context rather than a temporary request context.

Set `Options.AllowDeviceDetails` only when the caller authorizes target-side device descriptions and volume mount paths. The default is false. This option forwards `--allow-device-details` to the verified target executable; it does not grant directory browsing, file contents, or process control. Check the connected broker's advertised probes before requesting details. A successful SSH connection proves neither collector support nor access to every device.

`Options.AllowProcessDetail` separately grants read-only inspection of one identified process lifetime on Darwin and Linux. It defaults to false, forwards `--allow-process-detail`, and does not authorize signals or executable file reads. A desktop must request this information from the broker on the observed target, never resolve a remote PID or executable on the viewing machine.

`Options.AllowProcessInventory` grants a separate read of open files, TCP/UDP connections, or threads for one verified process. It defaults to false and forwards `--allow-process-inventory`. Neither detail nor process control grants inventory. On Linux, connections cover sockets visible in the selected process's network namespace; Unix sockets are listed with files. Check for partial results and permission denials before interpreting an empty list.

`Connect` requires a non-nil `*Options`; a nil argument wraps `os.ErrInvalid`. It snapshots validated manifest records, deployment directories, and SSH configuration slices rather than copying the whole options value through each deployment stage. Do not mutate the options or referenced values concurrently with `Connect`. Later caller edits cannot change the selected deployment snapshot.

## Release manifest and verification

A manifest is strict JSON with schema version 1 and at most 64 artifacts. Each platform/architecture target and each filename must be unique. Example:

```json
{
  "schema_version": 1,
  "artifacts": [
    {
      "name": "systems-broker_1.0.0_linux_amd64",
      "platform": "linux",
      "arch": "amd64",
      "version": "1.0.0",
      "sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
      "size": 12345678,
      "protocol": {"min": 1, "max": 1},
      "build": {
        "commit": "release commit",
        "time": "2026-11-13T00:00:00Z",
        "go_version": "go1.26.0",
        "cgo_enabled": false
      }
    }
  ]
}
```

The digest and size above illustrate the format, not a released artifact. Release generation must compute both from the actual file. Supported target names are `linux`, `darwin`, or `windows`, paired with `amd64` or `arm64`. Filenames contain only ASCII letters, digits, periods, underscores, and hyphens; hidden names, repeated periods, separators, and traversal are rejected. Manifest JSON rejects duplicate keys, unknown fields, excessive nesting, trailing documents, and input over one MiB.

`ParseManifest(data, trustedEd25519PublicKey, detachedSignature)` authenticates the exact manifest bytes before parsing. The signature must contain 64 raw bytes, and the trusted public key must contain 32 raw bytes. Decoding a release's base64 or hexadecimal envelope is the caller's responsibility. There is no JSON canonicalization requirement: sign the exact published file, including its whitespace. Supplying a key without a signature, or a signature without a key, fails closed.

Parsing owns a bounded snapshot of the input, public key, and signature before authentication and decoding. The exact authenticated bytes therefore also supply the decoded document.

Set `RequireSignature: true` to require authenticated input at connection time. The parsed manifest records a digest of its public fields, so changing a signed manifest invalidates its authenticated status. Do not mutate a manifest concurrently with `Connect`. Plain `json.Unmarshal` into `Manifest` also works for explicitly unsigned deployments; `Connect` validates the resulting structure but cannot authenticate its provenance. SHA-256 alone does not establish that a release is trusted.

`Protocol` is an inclusive compatibility range, defaulting to 1 through 1. Selection rejects a nonoverlapping artifact. The protocol client must still negotiate its own wire version; bootstrap does not perform the handshake. Build metadata records provenance and CGO use, not runtime capability proof. Prefer static Linux artifacts. A successful transfer does not prove that an arbitrary dynamic artifact's loader or ABI exists on the target.

The local artifact is opened beneath `ArtifactDir` using `os.OpenRoot`, must be a regular file of the declared size, and is hashed before upload. The remote private copy must match both size and SHA-256 before execution. Remote verification therefore also catches local modifications during transfer. Remote stdout never becomes executable instructions.

## Controlled deployment

POSIX discovery uses a fixed `sh` script with `uname` only for bootstrap OS, architecture, and kernel selection. Broker telemetry does not use this output. Windows discovery uses a fixed PowerShell script and .NET OS architecture information. Discovery output has a strict shape and an eight-KiB cap. Unexpected banners and malformed values fail instead of being interpreted.

On Linux and macOS, default deployment bases are `/tmp` and then the remote home directory. `RemoteDirs` can supply up to eight existing absolute directories, tried in order. Each attempt creates a cryptographically random session directory with mode `0700` under `umask 077`; ownership markers and upload files are private. A small fixed executable script tests execution before transferring the artifact. A `noexec` failure moves to the next base. If every base fails, the error asks the caller to configure another location. This check does not bypass application-control policies or emulate a native executable's ABI.

POSIX deployment bases are resolved to physical paths. Every directory in the ancestor chain must belong to root or the exec account. Group- or other-writable components require the sticky bit, which protects the trusted next component and the new session directory from another identity's rename or substitution. Untrusted chains are skipped before stale scans or uploads. The cache parent uses the same check.

Upload uses an exact byte count on the exec stdin stream. The fixed shell script checks size and SHA-256, applies mode `0700`, and launches the broker without a PTY. POSIX targets need `sh` (including `/bin/sh`), `uname`, `head -c`, `wc`, `find` with the documented permission and ownership checks, `mkdir`, `chmod`, `mv`, `rm`, and either `sha256sum` or `shasum`. Reconciliation needs `ps -p`; only disable it when the owner accepts having no stale-session sweep. The optional cache also needs `ln`, `cat`, and `sleep`. All caller-supplied path data is quoted; no remote value is evaluated as code.

Linux also requires `timeout` with `timeout SECONDS COMMAND` support. It bounds the target-side artifact read to `BootstrapTimeout`, rounded up to whole seconds. That deadline does not depend on a disconnected provider closing stdin, so a stranded upload can release its private stage.

A read-only root can work with an explicitly allowed, trusted, writable, executable volume. A distroless image with no shell, a stripped image without the required utilities, a target with only `noexec` staging, or a policy that denies this exec cannot use this bootstrap. No dependency install, remount, privilege change, or separate metric scraper is attempted.

Windows uses a random directory with inheritance disabled and an owner-only ACL. PowerShell's short encoded loader reads the exact length of a locally generated UTF-8 script before receiving the artifact. A native, unbuffered byte stream wraps the inherited stdin handle before the first prefix byte and remains the only reader during script loading, artifact upload, and broker input relay. The broker runs through `System.Diagnostics.Process`; native byte streams also carry inherited stdout and stderr without PowerShell text-pipeline conversion. A failed native launch retries the configured bases with another verified private copy. Windows requires Windows PowerShell 5.1 (`powershell.exe`), its .NET Framework APIs, and permission to compile the fixed native stream helper using `Add-Type`. Constrained Language Mode, execution policy, antivirus, and OpenSSH process-job behavior can restrict it; the library does not bypass those controls.

Windows OpenSSH opens its inherited pipes with `FILE_FLAG_OVERLAPPED`. .NET Framework's `ConsoleStream` can hang while waiting for stdin, and its writes omit the required `OVERLAPPED` structure. The bootstrap uses `ReadFile` and `WriteFile` with an event-backed operation, completes pending I/O through `GetOverlappedResult`, and pins each binary buffer until completion. This also preserves bytes when stdout or stderr fills and applies backpressure. EOF ends input normally; other native read/write errors propagate. Stream disposal cancels and completes an outstanding operation before releasing its event, without closing PowerShell's borrowed standard handles. See the [documented Framework/OpenSSH incompatibility](https://github.com/PowerShell/Win32-OpenSSH/issues/1314) and [native overlapped write requirements](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-writefile).

Only the locally generated loader code is gzip-compressed to stay below `cmd.exe`'s 8191-character command-line limit. Its decompression is bounded by its known, exact uncompressed length. The script prefix still precedes the artifact on stdin, and subsequent broker bytes stay on the same stream. Artifact and protocol bytes are never compressed, base64-encoded, or decoded as text. The quoted launcher contains no variables or backticks, so an outer PowerShell default shell cannot expand it before invocation. PowerShell diagnostics use text output, and progress is silenced before native helper initialization.

The loader invokes `Microsoft.PowerShell.Utility\Add-Type` directly. This keeps stock command resolution independent of unrelated modules exposed by an inherited `PSModulePath`. A cold Windows ARM diagnostic isolated the earlier delay before pipeline construction, not inside native pipe I/O or a compiler child; module-qualified invocation completed the unchanged 30-second upload/relay/failure/quoting scenarios without a warm-up or environment reset.

Before starting a child, the supervisor selects UTF-8 without a preamble for `Process.StandardInput`. The native input copy flushes the child's pipe after each write, so small protocol requests do not wait for EOF in a buffered `FileStream`. This prevents encoding preambles and buffered-handshake deadlocks at their source; it does not strip or reinterpret any wire bytes.

Windows path and marker values enter fixed scripts as base64-encoded UTF-8 data. Both the main script and detached watcher decode data expressions instead of inserting caller paths into PowerShell string literals, including paths containing Unicode quotation marks.

Real Windows OpenSSH deployment passed on native amd64 and arm64 in [run 43598109519](https://github.com/omniviewdev/systems-broker/actions/runs/43598109519): verified upload/launch, typed SDK snapshots and process watches, executable removal, and owned fixture cleanup. The fixture uses verified isolated OpenSSH 10.4; older built-in 9.5.6.4 leaked its disposable user profile independently of broker executable cleanup. See [tested conditions](platform-support.md) and [fixture lifecycle](testing.md#isolated-windows-native-and-ssh-target). Local macOS conformance does not establish macOS SSH deployment, and cross-compilation is not runtime proof.

## Lifecycle and diagnostics

`Connection` implements `io.ReadWriteCloser` and exposes the selected `Artifact`, discovered `Platform`, cache-hit status, `Wait`, and `Stderr`. Bootstrap status bytes are removed without consuming following protocol bytes. Bootstrap confirms preparation and integrity; process failures after launch appear through the transport and `Wait`. Always close the connection to release its owned transport, even after a natural broker exit. The protocol layer owns handshake deadlines, heartbeat deadlines, authorization, and subscription cleanup.

After negotiating a protocol client, close that client before canceling the exec lifetime for normal shutdown. This lets the peer receive `GOAWAY` before stdin EOF. Abrupt revocation can instead appear as a transport error on either side.

`Close` arms an independent transport abort deadline before sending stdin EOF and allows half the cleanup timeout for graceful exit. A stalled write, EOF, or termination request cannot delay the independent abort. The POSIX supervisor traps exit and termination, waits for its child, and removes its own private directory. SSH can request TERM for its own session; resource adapters do not need to support signals if EOF and disconnect satisfy the transport contract. Lifetime-context cancellation invokes the same bounded close path.

`MaxSessionDuration` is an optional hard cap for healthy sessions too. The verified broker enforces it on the target, and the owner also closes its transport at the cap. Without a configured cap, the broker uses its own default lifetime. Lost peers are separately detected by target-side protocol handshake and heartbeat deadlines. A routing failure that delays remote EOF can therefore delay cleanup; it is not an instant remote signal.

Windows cannot remove a running executable. If EOF does not suffice, a separate exec session writes a session-scoped stop request; the supervisor terminates and waits for its child before removal. A private detached PowerShell watcher also monitors parent exit, verifies child process start time and executable path, and handles parent termination where the target service permits the watcher to survive. It is a one-shot session cleanup process, not a service. No guarantee is made that Windows OpenSSH job termination leaves this watcher alive.

Future connections reconcile at most `StaleLimit` matching owned directories per deployment base, default 128 and maximum 1024. `ConnectExec` requires an explicit `OwnerID`. SSH `Connect` defaults to a stable digest of the address and username; use separate IDs for independent owners sharing an OS account. Reconciliation requires the expected directory name, private ownership, marker, and dead supervisor and child. PID reuse can retain a directory. An indeterminate launch marker is retained because a child might exist without a recorded PID. Symlinks, unrelated markers, live sessions, unknown directories, and unsafe permissions are never reclaimed. Set `DisableReconcile` if subsequent exec sessions cannot see the same process namespace.

Stderr is always drained, but only its first 64 KiB is retained. `Stderr` returns a truncation flag; `*bootstrap.Error` also retains bounded diagnostics and unwraps the original error. The bootstrap timeout defaults to 30 seconds, with a ten-minute maximum. Cleanup defaults to five seconds, configurable from 100 milliseconds through 30 seconds. The artifact transfer limit defaults to 128 MiB and cannot exceed one GiB. The live protocol stream is intentionally not captured; the protocol layer applies its own frame and queue limits.

Cleanup is best effort after disconnection and cannot be guaranteed after power failure, kernel panic, forced termination, inaccessible storage, or server-side process policies. Cleanup deadline errors explicitly warn that artifacts may remain. Stale scans deliberately favor retaining an ambiguous directory over deleting a live or unrelated one. Exec authentication establishes the target OS identity, not additional broker application privileges. The provider, target exec service, and owner of credentials and artifacts are trusted boundaries. Another process with the same OS identity can already inspect or alter that identity's files and processes.

## Optional bounded cache

Strict ephemeral mode is the default. `Cache.Enabled` must be explicitly set to retain executable content. The default cache directory is `.systems-broker-cache-v1` in the remote home. `Cache.Directory` can select another absolute path. Existing roots must have private ownership and an exact cache marker; bootstrap will not adopt an unrelated directory or change its permissions.

The cache is a direct-mapped content-addressed cache: the first digest word selects a fixed slot, and a full SHA-256 comparison authenticates the complete key. Hash collisions cause replacement or a cache miss, never execution of a different binary. Every hit is copied into a private session directory and verified again. Execution never depends on the cached pathname remaining present. Cache replacement can therefore run concurrently with active sessions without deleting a running executable.

`MaxBytes` defaults to 256 MiB and `MaxEntries` defaults to four. Each slot may contain at most `MaxBytes / MaxEntries` bytes; an artifact too large for that slot budget is rejected before deployment. Values are capped at 16 GiB and 256 slots. The bound covers retained binary payload; the small ownership marker, filesystem metadata, active session copies, and transient open files are separate. Cache readers tolerate concurrent replacement and reject incomplete or corrupt content. Writers use exclusive creation rather than an unbounded lock queue; a raced store can be skipped with a diagnostic. Different cache-limit settings cannot silently share the same root.

Eviction replaces only known slot files. Session cleanup never removes the opt-in cache. After all users of a cache stop, its owner can remove the explicitly configured cache directory to reclaim its payload and marker. Do not remove cache roots while clients are initializing them. A crash during initial marker creation can leave an uninitialized private root; bootstrap fails closed rather than claiming that directory. Inspect and remove that known root before retrying.

## Tests and runtime validation

Deterministic unit tests cover signature failures and mutation, owned validated snapshots, nil options, manifest limits and traversal, rooted local integrity, context cancellation during SSH negotiation, stalled SSH writes during close, bounded diagnostics, binary bootstrap boundaries, shell quoting, POSIX trusted ancestor chains and sticky directories, normal cleanup, conservative stale reconciliation, cache corruption, concurrent cache stores, quota bounds, and symlink rejection. The Unicode PowerShell path regression runs when a native PowerShell executable is available. Fuzz tests cover manifest JSON, artifact names, and bootstrap status framing. Benchmarks cover manifest parsing and bounded stderr ingestion.

On native Windows, `TestWindowsPowerShellOverlappedBinaryRelay` passes actual `FILE_FLAG_OVERLAPPED` named-pipe handles to Windows PowerShell 5.1. It forces pending prefix and upload reads, verifies a 10-MiB binary upload before EOF, and checks both relay directions with six MiB of non-text bytes, SHA-256 trailers, and deliberate stdout backpressure. PowerShell must exit and release its pending input operation while the caller still holds stdin open. `TestWindowsPowerShellOverlappedInputFailures` checks truncated prefix/upload EOF, corrupt-upload rejection, and readable diagnostics. These package regressions require no SSH server; they do not replace real OpenSSH deployment, ACL, process-job, or cleanup proof on Windows amd64 and arm64.

`TestWindowsPowerShellLoaderShellQuoting` invokes the exact generated command through both `cmd.exe` and an outer `powershell.exe`, without changing the OpenSSH default-shell registry setting. It checks binary prefix/payload boundaries and output with stdin left open.

`TestRealSSHDeployment` is opt-in and uses actual broker artifacts and a real SSH server. Configure `BROKER_SSH_ADDRESS`, `BROKER_SSH_USER`, `BROKER_SSH_KNOWN_HOSTS`, `BROKER_SSH_ARTIFACT_DIR`, and `BROKER_SSH_MANIFEST`. Supply authentication using `BROKER_SSH_IDENTITY`, `BROKER_SSH_AGENT_SOCK`, or `BROKER_SSH_PASSWORD`; encrypted keys can use `BROKER_SSH_IDENTITY_PASSPHRASE`. Optional `BROKER_SSH_REMOTE_DIR` selects one existing deployment base. Set `BROKER_SSH_MANIFEST_PUBLIC_KEY` and `BROKER_SSH_MANIFEST_SIGNATURE` to paths to the raw key and signature to require release authentication. The test covers host-key rejection, normal close, and lifetime cancellation. On Linux it also checks native memory and disconnect cleanup. Keep credential values out of logs and shell history.

Set `BROKER_SSH_HOST_KEY_ALGORITHMS` to a comma-separated list if the server advertises keys other than those pinned in the test known-hosts file.

`TestRealExecDeployment` and `TestRealExecRejectsUnsafeDeployment` run as an unprivileged Linux user using native child process pipes, not SSH. Set `BROKER_EXEC_ARTIFACT_DIR` to a directory containing a release artifact, `manifest.json`, the raw key `manifest.pub`, and detached `manifest.sig`. The tests compare broker memory against the target kernel, exercise shutdown and adapter disconnect, and reject mutated manifests, incompatible architecture, oversize artifacts, unavailable staging, and corrupt upload. Native pipe results do not establish the capabilities of a Kubernetes exec provider.

`TestLinuxUploadDeadlineWithOpenInput` verifies that Linux staging removes the private directory when the sender leaves stdin open but stops sending. The SSH disconnect case uses a short test-only `MaxSessionDuration` to check cleanup even when a proxy delays remote EOF.

The separate live harness exercises the complete SSH, protocol, and native-probe path; recorded Linux and Windows results are linked from [platform support](platform-support.md) and [performance evidence](performance.md). Normal deployment/cleanup results do not establish every `noexec` mount configuration, forced-server-termination path, or detached Windows watcher survival policy. Those claims require their own native scenario evidence rather than inference from a cross-build or script-generation test.

## Independent launch authority

`Options.FilesystemRoots`, `Options.ServiceGrants`, and `Options.AllowProcessControl` are independent owned startup snapshots. The local SDK exposes the same authority choices through `client.LocalOptions`. Empty grants and false process control preserve read-only defaults; deployment directories, cache paths, SSH identity and another domain's grants never supply authority.

Nonempty service grants become one validated `--service-control-policy` argument; explicit process control adds `--allow-process-control`. POSIX and Windows launchers treat policy encodings as data. Windows launch validation bounds the combined executable, quoting, flags, filesystem policy and service policy within the native 32,767 UTF-16-code-unit command-line limit. Exceeding that bound fails before broker execution and retains normal owned-artifact cleanup.

See [service-control policy and native effects](service-control.md), [filesystem roots](filesystem.md), and [package inventory](packages.md). Inventory adds no launch authority or package transaction permission.
