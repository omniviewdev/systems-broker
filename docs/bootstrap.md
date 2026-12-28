# Owner-authorized exec bootstrap

`pkg/bootstrap` deploys a verified release artifact over owner-authorized exec and returns its binary stdin/stdout transport. SSH and resource-provider exec use the same staging, integrity, and cleanup path. Bootstrap runs only its fixed discovery and deployment operations; it launches the broker with `--stdio`. It does not request a PTY, require target network access, open a listener, install a service, or elevate privileges. The protocol client is separate.

## Owner-supplied targets

Use `ConnectExec` with `ExecOptions.Open` to open an owned transport for one authorized resource instance. The backend owner selects the instance and OS identity, authenticates the provider, and checks that each exec targets the same instance. A reused pod name, node name, or container name is not a lifetime fence. `OwnerID` scopes stale reconciliation; it is not proof of target identity and must not contain a secret.

An exec adapter must preserve the generated argument vector, separate binary stdout and stderr, support streaming stdin concurrently with output, and send stdout-safe stdin EOF. Never use TTY mode or combine output streams. `Open` and `Start` take contexts for those operations only. An active session outlives the start context, and closing the transport must interrupt pending start, read, write, and wait operations without waiting for the remote process. The disconnect must send stdin EOF or terminate the owned remote exec. `Wait` reports exit or disconnection without discarding unread stdout.

Set `ExpectedOS` and `ExpectedArch` when the lease pins the target platform. A mismatch fails before upload. Use a release manifest from `ParseReleaseManifest` and `RequireReleaseSignature: true` for managed targets. Keep the provider client, credentials, exec handles, and arbitrary command access inside the backend owner. `Error` and `Stderr` can contain remote or provider messages; expose only renderer-safe status information.

Exec access does not imply host observation. Collectors see only the target identity, namespaces, mounts, and interfaces available to the launched process. For example, a container exec does not automatically gain access to node processes. Check broker-advertised capabilities and refuse deployment if the owner cannot provide the required binary streams, verified target identity, or staging prerequisites. Bootstrap never falls back to SSH or local data for such a target.

## SSH authentication and trust

`Connect` is the existing SSH convenience entry point. `OpenSSH` can also be supplied through `ExecOptions.Open` when a caller needs the generic path with platform pins.

The caller supplies `Options.SSHConfig`. Both `User` and `HostKeyCallback` are required. Use `golang.org/x/crypto/ssh/knownhosts.New` or a pinned host-key callback. The library cannot determine whether a caller-supplied callback actually checks trust; do not use `ssh.InsecureIgnoreHostKey` in production.

Authentication stays inside `x/crypto/ssh`. Populate `SSHConfig.Auth` with `ssh.PublicKeys(signer)`, `ssh.PublicKeysCallback(agentClient.Signers)`, `ssh.Password(password)`, or another supported method. Private-key parsing, encrypted-key passphrases, agent socket selection, passwords, known-hosts enrollment, and credential lifetime remain caller responsibilities; the separate [SSH client packages](#ssh-client-packages) implement them for callers that want the strict shared policy. Bootstrap does not read credential environment variables or forward an SSH agent to the server.

```go
hostKeyCallback, err := knownhosts.New(knownHostsPath)
if err != nil {
    return err
}
manifest, err := bootstrap.ReadManifest(ctx, manifestPath, nil, nil)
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

Set `Options.AllowDeviceDetails` only when the caller authorizes target-side device descriptions and volume mount paths. The default is false. This option forwards `--allow-device-details` to the verified target executable; it does not grant directory browsing, file contents, or process control. Check the connected broker's advertised probes before requesting details. A successful SSH connection proves neither collector support nor access to every device. `Options.AllowDriveTopology` independently forwards `--allow-drive-topology`, which exposes drive serial numbers, WWNs and enclosure identifiers from sysfs without sending any device command; it defaults to false and `AllowDeviceDetails` does not imply it. `Options.AllowEnclosureQueries` additionally forwards `--allow-enclosure-queries`, which sends read-only SES commands to enclosure processors; it defaults to false, requires `AllowDriveTopology`, and carries the risk described in [probes](probes.md#enclosure-queries---allow-enclosure-queries): some enclosure modules stall on these commands and reset, dropping disks.

`Options.AllowProcessDetail` separately grants read-only inspection of one identified process lifetime on Darwin and Linux. It defaults to false, forwards `--allow-process-detail`, and does not authorize signals or executable file reads. A desktop must request this information from the broker on the observed target, never resolve a remote PID or executable on the viewing machine.

`Options.AllowProcessInventory` grants a separate read of open files, TCP/UDP connections, or threads for one verified process. It defaults to false and forwards `--allow-process-inventory`. Neither detail nor process control grants inventory. On Linux, connections cover sockets visible in the selected process's network namespace; Unix sockets are listed with files. Check for partial results and permission denials before interpreting an empty list.

`Connect` requires a non-nil `*Options`; a nil argument wraps `os.ErrInvalid`. It snapshots validated manifest records, deployment directories, and SSH configuration slices rather than copying the whole options value through each deployment stage. Do not mutate the options or referenced values concurrently with `Connect`. Later caller edits cannot change the selected deployment snapshot.

## Shared SSH client

`NewSSHTransport(client)` returns an exec transport over an authenticated `*ssh.Client` that the caller keeps owning. Use it when one SSH connection must carry both the broker and other sessions, such as interactive shells:

```go
connection, err := bootstrap.ConnectExec(ctx, &bootstrap.ExecOptions{
    Open: func(context.Context) (bootstrap.ExecTransport, error) {
        return bootstrap.NewSSHTransport(client), nil
    },
    OwnerID:     ownerID,
    Manifest:    manifest,
    ArtifactDir: artifactDirectory,
})
```

Each exec is its own SSH session channel. `Close`, lifetime-context cancellation, a bootstrap failure at any stage, and the cleanup deadline end only the sessions that transport opened. None of them closes the client or its TCP connection, so other channels keep working. Start, stream I/O, and `Wait` return promptly after `Close` even if the server never answers: the transport relays stdio through local pipes and sends each channel close in the background. A server that never answers can keep its channel open until it answers or the caller closes the client; bootstrap cannot force that without closing the shared connection. `Close` therefore still reports "cleanup deadline exceeded; remote artifacts may remain" when the broker does not exit in time. Return a new transport from every `Open` call. The caller owns reconnect policy and the client's lifetime; an `sshroute.Conn` adds keepalives.

A start decides under a lock whether to send its exec request; once it has seen that its context ended or its transport closed, it does not send it. Once it has decided to send, the request can still reach the server after the start returned, for example while a key exchange delays the write. From that point every failure except an explicit refusal by the server, including a cancellation, a lost connection, and a `Close` that wins against a started session, wraps `bootstrap.ErrOutcomeUnknown`, also in the `ConnectExec` stage error: the command may have started. When the SSH connection ends before the broker reports its exit, `Wait` wraps `bootstrap.ErrConnectionLost`. Both the owned `OpenSSH` transport and `NewSSHTransport` follow these rules.

## SSH client packages

These packages are separate from bootstrap and from the broker protocol. They never start a broker or add a command API to it.

- `pkg/sshtarget` describes one SSH endpoint: host, port, user, `HostKeyAlias`, agent socket, identity, certificate, and known-hosts files, `ProxyJump` references, and `HashKnownHosts`. It holds data only.
- `pkg/sshconfig` resolves a bounded, static subset of local OpenSSH configuration into a `Target` (`Discover`, `Resolve`, `ResolveJump`, `KnownHostsDefaults`). With an empty path it reads `~/.ssh/config` and then the system `ssh_config` (`/etc/ssh/ssh_config`, or, as openSUSE's OpenSSH does when that file is absent or a dangling symlink, `/usr/etc/ssh/ssh_config`, or `%ProgramData%\ssh\ssh_config` on Windows; relative `Include` lines of the system file resolve against `/etc/ssh`, also in the openSUSE file, or `%ProgramData%\ssh`), first value winning, as OpenSSH does; an explicit path is read alone, as with `ssh -F`. `Match final` and `Match canonical` follow OpenSSH's `match_cfg_line`: they hold only in a second pass over every file, which `Match final` requests, and that pass adds only options still unset. In that pass `Host` patterns and `Match host` compare the resolved host name, while `Match originalhost` keeps the typed alias, and a `HostName` that only that pass would set has no effect, as `ssh -G` shows on OpenSSH 10.0 and 10.6. On Fedora, whose system file requests the final pass, a `Host *.example.com` block therefore applies to an alias whose `HostName` is in that domain. Hostname canonicalization stays refused. `Host` and `Match` patterns are only compared with names, so any printable pattern is accepted, such as systemd's `machine/*` and `machine/.host`; only the requested alias and the resulting host name must be plain host names, and an alias that such a block matches, like `.host`, is refused by its `ProxyCommand`. Like OpenSSH it refuses a configuration or included file that another user could change, naming the path, its mode, and a `chmod` that corrects it. Words are split as OpenSSH splits them: `#` starts a comment only at the start of a word, and single quotes, double quotes, and backslash escapes are removed. It never runs `Match exec`, `ProxyCommand`, or other commands. An option that applies to the host is either imported, explicitly ignored because ignoring it cannot weaken or redirect the connection (`LogLevel`, `SendEnv`, the GSSAPI and host-based options, which are never used, `ForwardX11Trusted`, which matters only with the refused `ForwardX11`, and a few display settings), accepted only when disabled, or refused with an `IncompatibilityError` naming the option, for example `ProxyCommand` or `RevokedHostKeys`. Complete `Ciphers`, `MACs`, `KexAlgorithms`, `HostKeyAlgorithms`, `PubkeyAcceptedAlgorithms`, and `CASignatureAlgorithms` lists and `RequiredRSASize` are imported as restrictions; `sshauth` intersects them with its secure built-in sets and fails when nothing is left; an empty list counts as unset. A list that begins with `+`, `-` or `^`, as macOS's `/etc/ssh/crypto.conf` writes them, edits those built-in sets (`golang.org/x/crypto/ssh`'s `SupportedAlgorithms`, with the certificate forms for `PubkeyAcceptedAlgorithms`) as OpenSSH edits its defaults: `+` adds nothing, because the sets already hold every algorithm the client supports without known security issues, so a named insecure algorithm stays off; `-` removes the matches of its patterns (`*`, `?`); `^` moves the matches to the front. A name the client does not know is ignored, a negated pattern is refused, a name inside the list that begins with `+`, `-` or `^` (`-aes128-ctr,-aes192-ctr`) is refused, and a list that leaves nothing is refused. An exchange counts under the one name the client knows: `-curve25519-sha256` removes it, while its older OpenSSH name `curve25519-sha256@libssh.org` matches nothing. An `alias` node reads these lists for itself; for a node without `alias` the lists of ssh_config apply only to its jump hosts (see [ssh-access.md](ssh-access.md)). `HostKeyAlgorithms` only selects: the order still comes from the host's known keys. A user key that `PubkeyAcceptedAlgorithms` or `RequiredRSASize` excludes is not offered, and `Credentials.Hints` names it by fingerprint. Debian's default `ssh_config` and Fedora's and RHEL's, with `Match final all` and the system crypto policy, import without changes.
- `pkg/sshauth` builds an `ssh.ClientConfig` for a `Target` without reading from a terminal. `Build(ctx, target, prompter, options...)` loads identity and certificate files with private-file checks, selects agent keys, and verifies hosts against the union of the configured known-hosts files. `WithSigners` adds in-memory keys, such as one from a credential store; they pass the same algorithm and key-size checks as files. `WithPinnedHostKeys` verifies the host against exactly the given plain keys instead of trust records, while `@revoked` entries of the configured files still refuse a key; an explicitly empty or `none` file list reads no file. Passphrases, passwords, and keyboard-interactive answers come only from the caller's `Prompter`; each `Prompt` names its `Target` so a UI can tell route hops apart. A refused prompt is not followed by another method's prompt. Without a prompter, an identity that needs input fails instead of blocking. `Build` also returns `*Credentials`: close them after the handshake; `ForDial` binds prompts to one dial and `Hints` explain a refusal, such as an expired user certificate. The context of `Build` bounds authentication only; host-key checks during later key exchanges depend only on the trust snapshot.
- `pkg/sshroute` dials a `Route` and returns a `Conn` whose `Client()` is the authenticated target client. Each jump `Hop` pairs a `Target` with its own client configuration, so every hop verifies its own host key and credentials; hops can come from structured data or from `ResolveJumps`, which expands ProxyJump references with at most four hops and no cycles. A target with an unresolved `ProxyJump` is refused. A hop's `CheckAddress` decides about every address that this computer dials for that hop, after name resolution and before the connection; a refused address is never connected to. After the connect it runs again on the address reached, and a connection whose local and remote addresses are equal is refused, before the SSH handshake; that ends the dial without trying the next address. When the TCP dial fails, also at the time limit, and the check refused an address, the dial fails with `*AddressRefusedError`, which names the refused and the dialled addresses. It never runs for a hop that a jump host or `Parent` dials. `RefuseThisComputer` refuses loopback, unspecified and interface addresses of this computer and the IPv4 ranges of its loopback interfaces. `Route.Parent` starts a route from an existing client that the route never closes. The whole route may spend at most 30 seconds waiting for its servers; time in a prompt does not count, so only the caller's context bounds a dial with prompts, and prompts of hops with `Credentials` end when `Dial` returns. Cancellation returns at once, and every error names its hop. `Close` is bounded to two seconds even when a `Parent` connection stalls. The `Conn` sends a keepalive every 15 seconds on its own target connection, never on a borrowed parent. Any received byte, a failure reply, or session data counts as life, so a slow link whose answers queue behind data stays open; after three intervals with a probe outstanding and nothing received it closes the route, and `Wait` and every session on it report a lost connection (`ErrKeepaliveTimeout`, which wraps `ErrConnectionLost`). Through a `Parent`, the route reads and writes its channel through local pipes and closes them first, so closing it ends its clients, also those of its jumps, even when the parent connection is stalled. The channel close then follows the bytes already written, or comes after two seconds when the stalled parent does not take them; only in that case can the last bytes be lost. RFC 4254 requires an answer to every global request that wants one, and OpenSSH servers always answer, so an idle server that neither answers nor sends anything for three intervals is treated as dead; there is no option to change this. Timers count awake time, so a suspended laptop that resumes with a healthy connection keeps it.
- `pkg/sshshell` starts the login shell or a fixed argument vector in a terminal on a caller-owned client. `Start` quotes every argument so that sh, bash, dash, ksh, zsh, and fish pass it unchanged and csh and tcsh do not expand `!`: ordinary bytes go inside single quotes, while `'`, `\`, and `!` are escaped with a backslash outside them. It rejects NUL, CR, LF, and characters above U+FFFF, which tcsh truncates, and refuses a command line for a server that identifies as Windows, whose shells parse differently. A `Start` that has seen its cancellation does not send the command; once it decided to send it, any failure except an explicit refusal, including a lost connection, wraps `ErrOutcomeUnknown`, because the request may reach the server even after `Start` returned. `Resize` sends window changes. `Wait` reports an exit status or signal, `ErrConnectionLost` when the connection ended first, and `ErrNoExitStatus` when a live server omitted the status; unread input never turns exit 0 into an error, a failed output write ends the session, and the first result is final. Detecting a dead connection is the connection owner's job, for example `sshroute`'s keepalive. `Close` and context cancellation end only that session. This is a client-side SSH feature with the authority of the SSH account; the broker itself still has no shell, terminal, or arbitrary command API.

Host-key trust is never silent. Host names are canonicalized once: lowercase as in OpenSSH, without the trailing dot of a fully qualified name, and with IP literals in canonical form and IPv4-mapped IPv6 written as IPv4, for lookup, enrollment, and the recorded line. Plain known-hosts patterns are compared in the same form, so a different key for a host recorded in a plain line is always "changed", whatever the spelling. A hashed record matches only the exact name it hashed; it is checked under the canonical name and the name as written, but a hashed record made from another spelling, such as one with a trailing dot, is not found, and that host looks unknown. A plain key for a host that only `@cert-authority` records name fails with "no trusted host certificate", not as a changed key, and cannot be enrolled. Negotiation offers the algorithms of keys already recorded for the host in lines without a marker first, certificates first only when a matching `@cert-authority` record exists, and Ed25519 first when nothing is recorded, so a server with several host keys presents the one on record. An unrecognized plain host key returns `*sshauth.UnknownHostError` with the host, algorithm, SHA-256 fingerprint, target database, and the exact known-hosts line, hashed when `HashKnownHosts` is set. The handshake stops there, so no authentication, channel, or later hop follows. After an explicit user decision, `TrustHost` appends exactly that line to the first configured database under a private lock, then the caller builds a new configuration and connects again. `TrustHost` accepts only the unmodified error value that `Build` produced; a lock left by a crashed enrollment is named in the error with the command that removes it. Changed and revoked keys, unknown host certificate authorities, and pinned-key mismatches (`ErrPinnedHostKeyMismatch`) fail without an enrollment path. Unsafe permissions are refused with `*sshauth.PermissionError`, which names the path, its mode, and a command that corrects it. See [security](security.md#ssh-client-trust-and-sessions) for the trust-file requirements.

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

`ReadManifest(ctx, path, key, signature)` reads a manifest file and parses it like `ParseManifest`. It rejects anything but a nonempty regular file of at most one MiB before reading it.

`ParseManifest(data, trustedEd25519PublicKey, detachedSignature)` authenticates the exact manifest bytes before parsing. The signature must contain 64 raw bytes, and the trusted public key must contain 32 raw bytes. Decoding a release's base64 or hexadecimal envelope is the caller's responsibility. There is no JSON canonicalization requirement: sign the exact published file, including its whitespace. Supplying a key without a signature, or a signature without a key, fails closed.

Parsing owns a bounded snapshot of the input, public key, and signature before authentication and decoding. The exact authenticated bytes therefore also supply the decoded document.

`ParseReleaseManifest(data, signature, version)` checks a manifest of this project's releases: `data` is the exact `manifest.json`, `signature` the 64 raw bytes of `manifest.json.sig` from the same release, and `version` the release the program pins, such as `v0.2.0`. It accepts a signature by any key in `ReleasePublicKeys()`, the Ed25519 keys embedded from `pkg/bootstrap/release.pub.pem`, and refuses a manifest whose artifacts have another version, so an older signed release cannot replace the pinned one. [Releasing](releasing.md#signatures-and-the-release-key) describes the key id and the change of a key. Both functions return an error if the embedded key file is malformed.

```go
data, err := os.ReadFile(filepath.Join(releaseDir, "manifest.json"))
if err != nil {
    return err
}
signature, err := os.ReadFile(filepath.Join(releaseDir, "manifest.json.sig"))
if err != nil {
    return err
}
manifest, err := bootstrap.ParseReleaseManifest(data, signature, "v0.2.0")
if err != nil {
    return err
}
// Pass manifest with RequireReleaseSignature: true.
```

Set `RequireReleaseSignature: true` to require, at connection time, a manifest that `ParseReleaseManifest` checked with a release key; `Manifest.ReleaseSignatureVerified` reports it. `RequireSignature: true` only requires a manifest whose signature was checked with some key, including any key the caller passed to `ParseManifest`. The parsed manifest records a digest of its public fields, so changing a signed manifest invalidates its authenticated status. Do not mutate a manifest concurrently with `Connect`. Plain `json.Unmarshal` into `Manifest` also works for explicitly unsigned deployments; `Connect` validates the resulting structure but cannot authenticate its provenance. SHA-256 alone does not establish that a release is trusted.

`Protocol` is an inclusive compatibility range, defaulting to 1 through 1. Selection rejects a nonoverlapping artifact. The protocol client must still negotiate its own wire version; bootstrap does not perform the handshake. Build metadata records provenance and CGO use, not runtime capability proof. Prefer static Linux artifacts. A successful transfer does not prove that an arbitrary dynamic artifact's loader or ABI exists on the target.

The local artifact is opened beneath `ArtifactDir` using `os.OpenRoot`, must be a regular file of the declared size, and is hashed before upload. The remote private copy must match both size and SHA-256 before execution. Remote verification therefore also catches local modifications during transfer. Remote stdout never becomes executable instructions.

## Controlled deployment

POSIX discovery uses a fixed `sh` script with `uname` only for bootstrap OS, architecture, and kernel selection. Broker telemetry does not use this output. Windows discovery uses a fixed PowerShell script and .NET OS architecture information. Discovery output has a strict shape and an eight-KiB cap. Unexpected banners and malformed values fail instead of being interpreted. A target that answers discovery, but not as a supported platform (a malformed or unexpected answer, an unsupported OS or architecture, or one other than `ExpectedOS`/`ExpectedArch`), fails in stage `discovery` with an error that matches `errors.Is(err, bootstrap.ErrUnsupportedTarget)`: trying again repeats it. A discovery failure without it, such as a transport or session error, may pass. Without `ExpectedOS`, a failed POSIX probe is followed by the PowerShell probe, and the joined error can match the sentinel even when the POSIX probe failed in transport.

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

Real Windows OpenSSH deployment passed on native amd64 and arm64 in run 43598109519 of 2026-11-14 (no longer available): verified upload/launch, typed SDK snapshots and process watches, executable removal, and owned fixture cleanup. The fixture uses verified isolated OpenSSH 10.4; older built-in 9.5.6.4 leaked its disposable user profile independently of broker executable cleanup. See [tested conditions](platform-support.md) and [fixture lifecycle](testing.md#isolated-windows-native-and-ssh-target). Local macOS conformance does not establish macOS SSH deployment, and cross-compilation is not runtime proof.

## Lifecycle and diagnostics

`Connection` implements `io.ReadWriteCloser` and exposes the selected `Artifact`, discovered `Platform`, cache-hit status, `Wait`, and `Stderr`. Bootstrap status bytes are removed without consuming following protocol bytes. Bootstrap confirms preparation and integrity; process failures after launch appear through the transport and `Wait`. Always close the connection to release its owned transport, even after a natural broker exit. The protocol layer owns handshake deadlines, heartbeat deadlines, authorization, and subscription cleanup.

After negotiating a protocol client, close that client before canceling the exec lifetime for normal shutdown. This lets the peer receive `GOAWAY` before stdin EOF. Abrupt revocation can instead appear as a transport error on either side.

`Close` arms an independent transport abort deadline before sending stdin EOF and allows half the cleanup timeout for graceful exit. A stalled write, EOF, or termination request cannot delay the independent abort. The POSIX supervisor traps exit and termination, waits for its child, and removes its own private directory. SSH can request TERM for its own session; resource adapters do not need to support signals if EOF and disconnect satisfy the transport contract. Lifetime-context cancellation invokes the same bounded close path.

`MaxSessionDuration` is an optional hard cap for healthy sessions too. The verified broker enforces it on the target, and the owner also closes its transport at the cap. Without a configured cap, the broker uses its own default lifetime. Lost peers are separately detected by target-side protocol handshake and heartbeat deadlines. A routing failure that delays remote EOF can therefore delay cleanup; it is not an instant remote signal.

Windows cannot remove a running executable. If EOF does not suffice, a separate exec session writes a session-scoped stop request; the supervisor terminates and waits for its child before removal. A private detached PowerShell watcher also monitors parent exit, verifies child process start time and executable path, and handles parent termination where the target service permits the watcher to survive. It is a one-shot session cleanup process, not a service. No guarantee is made that Windows OpenSSH job termination leaves this watcher alive.

Future connections reconcile at most `StaleLimit` matching owned directories per deployment base, default 128 and maximum 1024. `ConnectExec` requires an explicit `OwnerID`. SSH `Connect` defaults to a stable digest of the address and username; use separate IDs for independent owners sharing an OS account. Reconciliation requires the expected directory name, private ownership, marker, and dead supervisor and child. PID reuse can retain a directory. An indeterminate launch marker is retained because a child might exist without a recorded PID. Symlinks, unrelated markers, live sessions, unknown directories, and unsafe permissions are never reclaimed. Set `DisableReconcile` if subsequent exec sessions cannot see the same process namespace.

Stderr is always drained, but only its first 64 KiB is retained. `Stderr` returns a truncation flag; `*bootstrap.Error` also retains bounded diagnostics and unwraps the original error. The bootstrap timeout defaults to 30 seconds, with a ten-minute maximum. Cleanup defaults to five seconds, configurable from 100 milliseconds through 30 seconds. The artifact transfer limit defaults to 128 MiB and cannot exceed one GiB. The live protocol stream is intentionally not captured; the protocol layer applies its own frame and queue limits.

A closed exec channel closes the supervisor's stdout and stderr. The POSIX supervisor ignores SIGPIPE, so a status or diagnostic write after a canceled upload fails instead of killing the shell, and its exit trap still removes the private directory; the broker itself starts with default SIGPIPE handling. If the supervisor is killed outright (`SIGKILL`, server shutdown), its directory remains, and the next connection with the same `OwnerID` reconciles it once the supervisor and child are gone.

Cleanup is best effort after disconnection and cannot be guaranteed after power failure, kernel panic, forced termination, inaccessible storage, or server-side process policies. Cleanup deadline errors explicitly warn that artifacts may remain. Stale scans deliberately favor retaining an ambiguous directory over deleting a live or unrelated one. Exec authentication establishes the target OS identity, not additional broker application privileges. The provider, target exec service, and owner of credentials and artifacts are trusted boundaries. Another process with the same OS identity can already inspect or alter that identity's files and processes.

## Optional bounded cache

Strict ephemeral mode is the default. `Cache.Enabled` must be explicitly set to retain executable content. The default cache directory is `.systems-broker-cache-v1` in the remote home. `Cache.Directory` can select another absolute path. Existing roots must have private ownership and an exact cache marker; bootstrap will not adopt an unrelated directory or change its permissions.

The cache is a direct-mapped content-addressed cache: the first digest word selects a fixed slot, and a full SHA-256 comparison authenticates the complete key. Hash collisions cause replacement or a cache miss, never execution of a different binary. Every hit is copied into a private session directory and verified again. Execution never depends on the cached pathname remaining present. Cache replacement can therefore run concurrently with active sessions without deleting a running executable.

`MaxBytes` defaults to 256 MiB and `MaxEntries` defaults to four. Each slot may contain at most `MaxBytes / MaxEntries` bytes; an artifact too large for that slot budget is rejected before deployment. Values are capped at 16 GiB and 256 slots. The bound covers retained binary payload; the small ownership marker, filesystem metadata, active session copies, and transient open files are separate. Cache readers tolerate concurrent replacement and reject incomplete or corrupt content. Writers use exclusive creation rather than an unbounded lock queue; a raced store can be skipped with a diagnostic. Different cache-limit settings cannot silently share the same root.

Eviction replaces only known slot files. Session cleanup never removes the opt-in cache. After all users of a cache stop, its owner can remove the explicitly configured cache directory to reclaim its payload and marker. Do not remove cache roots while clients are initializing them. A crash during initial marker creation can leave an uninitialized private root; bootstrap fails closed rather than claiming that directory. Inspect and remove that known root before retrying.

## Tests and runtime validation

Deterministic unit tests cover signature failures and mutation, owned validated snapshots, nil options, manifest limits and traversal, rooted local integrity, context cancellation during SSH negotiation, stalled SSH writes during close, bounded diagnostics, binary bootstrap boundaries, shell quoting, POSIX trusted ancestor chains and sticky directories, normal cleanup, conservative stale reconciliation, cache corruption, concurrent cache stores, quota bounds, and symlink rejection. The Unicode PowerShell path regression runs when a native PowerShell executable is available. Loopback SSH tests run an in-process server whose exec requests use the local POSIX shell. They show that a shell session on the shared client keeps working after a normal broker exit, close, lifetime cancellation, a failure at each bootstrap stage from discovery through remote integrity, and cancellation while the upload is blocked on a stalled server. Route tests show that every jump verifies its own host key, that an unknown key returns enrollment data before any authentication or later hop, and that changed and pinned-mismatch keys are never enrollable. The exec fixture closes a command's pipes on channel close, as sshd does, so a canceled upload must clean up without a signal; further tests cover starts canceled before and after the command request, lost connections, keepalive closure of a stalled connection, bounded close through a stalled parent, prompt time outside the dial limit, and a generated corpus of hostile arguments under every installed login shell family. Fuzz tests cover manifest JSON, artifact names, and bootstrap status framing. Benchmarks cover manifest parsing and bounded stderr ingestion.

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
