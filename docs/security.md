# Security model

## Release status

This is an in-progress systems broker, not an audited production security boundary. The controls below are required design and review criteria. Their presence in this document does not certify implementation or test results. [Milestone acceptance](implementation-plan.md) tracks the evidence needed before release. Do not expose a development broker to untrusted clients or grant extra privileges merely to bypass a capability failure.

## Trust boundaries

SSH authenticates an OS session and protects transport confidentiality and integrity. The SSH server and remote OS can observe or alter the broker's execution and telemetry. The client trusts its local executable, artifact manifest trust policy, signing keys when used, and host-key database. Host-key verification is mandatory; silently accepting unknown keys or using an insecure callback is not an acceptable default.

The broker runs as the authenticated remote account. OS permissions remain the upper bound on access. A successful SSH login does not authorize all application operations. The broker must independently authorize each typed action and default to read-only observation. There is no second password scheme for stdio. Future non-SSH transports require a separate security review.

The byte-stream peer, requests, filters, native responses, resource names, filenames, and remote discovery results are untrusted inputs. Even an authenticated peer can exhaust resources or send malformed frames. A compromised kernel cannot provide trustworthy telemetry; this broker does not attempt to attest a hostile remote OS.

## Default policy and sensitive fields

- Do not open a network listener, install a daemon, elevate privileges, or allocate a PTY by default. Bootstrap never requests a PTY; only an explicit client-side `pkg/sshshell` session does.
- Do not expose arbitrary commands, arbitrary filesystem reads, dynamic library loading, or a generic privileged execution API.
- Keep typed process-control and exact systemd unit/action grants independent, explicit, and disabled by default. A client flag cannot raise OS privileges or override broker policy. Native job submission is not completion; cancellation and transport loss never authorize automatic retries.
- Do not collect environment variables, credentials, authentication material, or sensitive logs by default.
- Treat arguments, executable paths, account home directories, endpoints, process associations, and service details as sensitive host information. Request expensive or sensitive enrichment explicitly and avoid copying it into diagnostics.
- Keep event history transient and bounded. Persistence by a client is a separate consent and retention decision. Do not log raw frame bodies, private keys, signed manifest secrets, or potentially secret process arguments during failures.

The sensors probe is always available. Reading an NVMe temperature makes the kernel's nvme driver send an admin command to the drive, and the amdgpu, radeon and nouveau drivers can ask the GPU, at most once per 30 s; drivetemp values are never read.

Drive topology has its own default-off flag, `--allow-drive-topology`, instead of widening `--allow-device-details`. Existing device-details grants cover device classification and mount points only; this probe adds drive serial numbers and WWNs, which identify hardware globally (asset, warranty and tracking data), device-mapper, md and ZFS volume names, enclosure identifiers, and, only with the separate `--allow-enclosure-queries` grant, SCSI commands sent to enclosure processors. Silently adding these to an existing grant would change what deployed launch policies authorize. Treat serials, WWNs and the drive keys that embed them as sensitive identifiers; do not copy them into diagnostics or logs. SES page bytes are untrusted device input: every length is checked before use, element counts and labels are bounded, labels must be printable ASCII, and a page that fails validation is discarded whole. The broker cannot send any SCSI command outside its fixed read-only allowlist, never opens disk nodes, and opens generic nodes read-only, so the kernel's read-safe command filter still applies to non-root users. A person may pull a drive because of a slot record, so a slot names a drive only under the [join rule](metrics.md#join-rule), and `NO_OS_DEVICE` requires proof; ambiguous or contradicting evidence leaves the slot unnamed and unspecified. SES commands are a separate grant because they can disturb storage: enclosure modules such as NetApp IOM6 are reported to stall on them and reset, dropping disks, so a monitoring tool sends none by default, refuses known-risk modules even with the grant, and never queries a processor again after a timeout or transport failure in the same broker process.

Process actions must check a complete stable identity, not only PID, immediately before acting. Linux pidfds are preferred where available because a separate identity check followed by a PID-based signal remains vulnerable to reuse. If equivalent identity protection cannot be established, report unsupported or stale identity rather than claiming race-free control.

## SSH bootstrap and executable integrity

Artifact selection must accept only supported platform and architecture identifiers and safe artifact basenames. A manifest must carry SHA-256, size, version, protocol range, and build metadata. Validate bounds and protocol compatibility before upload. A digest proves integrity relative to a manifest; an attacker who replaces both can defeat an unsigned manifest. Obtain manifests through a trusted channel or verify a detached Ed25519 signature with a separately trusted public key. Verification covers the exact manifest bytes, not reserialized JSON. Signature verification does not make an untrusted release author trustworthy.

Use a private, unpredictable temporary directory owned by the SSH account. Reject path traversal, unexpected symlinks, writable-by-other-user executable placement, and ambiguous ownership. Transfer through a bounded channel and verify size and hash before execution. Apply restrictive directory and executable permissions on POSIX. Windows needs native ACL and executable-lifetime validation; POSIX permission strings do not prove Windows isolation.

SSH exec may invoke the account's configured shell. Restrict bootstrap to fixed operations with correctly quoted data and validated paths. Do not interpolate remote discovery output as commands. Shell use is limited to controlled deployment; no collector may parse `ps`, `ss`, `ip`, `netstat`, `systemctl`, PowerShell, or similar presentation output. Native logs are the one collector that runs a tool: only with `--allow-logs`, it runs `/usr/bin/journalctl` or `/usr/bin/log` with fixed arguments, without a shell, and reads their JSON output. Log messages can contain secrets. The separately started package owner runs Homebrew; see [package management](package-management.md). A noexec fallback must preserve the same isolation and integrity checks, not bypass permission policy.

Caching is opt-in and content-addressed. Cached executables require hash revalidation, ownership checks, concurrency control, a storage budget, and explicit cleanup policy. Strict ephemeral mode must not silently enable persistent cache state.

## SSH client trust and sessions

`pkg/sshauth`, `pkg/sshconfig`, `pkg/sshroute`, and `pkg/sshshell` run in the client application, not on the target. They keep these properties:

- Private identity files must be owned by the current user and inaccessible to group and other users; on macOS any allow ACL is also rejected. Files are size-bounded, and key material read from them is cleared after use. In-memory signers from `WithSigners` stay owned by the caller.
- Keys must use RSA-SHA2 (2048 to 8192 bits), Ed25519, ECDSA, security-key, or ML-DSA algorithms. SHA-1 RSA signatures, weak RSA keys, and nested or weakly signed certificates are rejected for identities, agents, certificates, and host keys.
- On POSIX, known-hosts files must be regular, not symlinks, owned by the user or root, and not writable by group or other users, with the same rule for every ancestor directory unless it is sticky. Disabled or null-device trust databases are refused. A refusal is a `PermissionError` naming the path, its mode, and a command that corrects it, such as `chmod go-w`; for a path owned by another user it says to inspect the content before taking ownership; a directory created under umask 0002 is refused until corrected. Trust is read once into a private snapshot; a configuration keeps that snapshot, so build again after enrollment.
- Host names are lowercased, stripped of a trailing dot, and IP literals canonicalized, with IPv4-mapped IPv6 as IPv4, before lookup, enrollment, and recording, and plain known-hosts patterns are compared the same way, so a changed key in a plain record cannot pass as unknown under another spelling of the name. A hashed record matches only the spelling it hashed.
- An unknown plain host key never connects: `UnknownHostError` carries the enrollment record, and `TrustHost` appends exactly that key once, to an owned `0700` directory and `0600` file, under an exclusive lock. On Windows the directory and the file must be owned by the user, SYSTEM or Administrators, and only those principals and TrustedInstaller may have any access, inherited or explicit, so the DACL that Windows OpenSSH's `~/.ssh` inherits from the profile passes; a directory or file that `TrustHost` creates gets a protected owner-only DACL. Private keys follow the same rule. It fails closed if any configured database, its directory, or the file changed since the error, and refuses a constructed or modified error. Changed keys, revoked keys, unknown host certificate authorities, and pinned-key mismatches have no enrollment path.
- `WithPinnedHostKeys` replaces trust records with exact plain keys and limits negotiation to their algorithms; `@revoked` entries in the configured files still refuse a key, and an explicitly empty or `none` file list reads none. An empty pin list fails instead of trusting any host.
- Host-key verification during a later key exchange depends only on the trust snapshot, never on the context of `Build`.
- OpenSSH configuration import is static and bounded: no command execution, environment-selected agents, disabled host-key checking, or unbounded includes. Configuration files that another user could change are refused, and options that apply to the host but are not supported are refused by name, including from the system `ssh_config`. Algorithm lists and `RequiredRSASize` only narrow the secure built-in sets; they never enable an algorithm that the defaults exclude, also not in the `+`, `-` and `^` forms that edit those sets.
- Each route hop authenticates and verifies with its own configuration. A jump never borrows the target's trust or credentials, and routes allow at most four jumps.
- A hop's `CheckAddress` runs in the dialer for every address that this computer connects to for that hop, after name resolution, so a name with several addresses cannot slip one past it; a refused address gets no TCP connection. After the connect it runs again on the address reached, and a connection whose local and remote addresses are equal is refused; both close the connection before the SSH handshake, so no host key is offered. That narrows the window of an address that becomes this computer's during a dial but does not close it: an address that appears and disappears again within one dial can still be reached. It cannot see what a jump host or a `Parent` dials, and never runs there. `RefuseThisComputer` refuses loopback, unspecified and interface addresses of this computer and the IPv4 ranges of its loopback interfaces, so that its own SSH server cannot answer for a host that a remote source named; it does not know a port forward or NAT of another address back to this computer.
- Prompts reach only the caller's `Prompter`, never a terminal, with bounded counts and sizes; server text in a prompt is untrusted. A refused prompt ends prompting for that dial, and prompts end when the dial ends.
- A shell from `pkg/sshshell` runs with the SSH account's authority on a session channel that the caller requested. Its arguments are quoted as data for sh, bash, dash, ksh, zsh, fish, csh, and tcsh; other login shells and Windows servers are unsupported, and Windows command lines are refused. A start that has seen its cancellation does not send its command; once it decided to send, every failure except an explicit refusal reports an unknown outcome, so a caller never assumes that a possibly started command did not run. The broker protocol has no shell or command API, and these packages add none; `NewSSHTransport` and `pkg/sshshell` never close the shared client.
- A route's keepalive closes a connection that stops answering and receives nothing, also through a stalled parent; sessions then report a lost connection rather than waiting forever.

## Input and resource controls

Validate lengths before allocation and reject malformed, truncated, oversized, or illegal-state frames. Bound concurrent streams, control queues, per-stream queues, pending encoded bytes, subscription count, sampling frequency, collection work, lookup concurrency, journal records/age/bytes, and operation duration. Credit arithmetic must reject overflow, underflow, and invalid grants. Data backpressure must never consume the capacity needed for cancellation, heartbeat, or window updates.

The runtime's default list page is 256 records and its maximum is 4096. Native collection is capped at 65536 records and must report partial visibility at the cap. A page limit is not sufficient if collection or native-message decoding allocates an unbounded table first. Check all stages, including native response buffers, ownership maps, enrichment, encoding, and replay. Native calls that cannot be cancelled require bounded concurrency and explicit limitations; a context parameter alone does not prove cancellation.

Respect authorization, fields, namespaces, and sensitivity when sharing collectors. A subscription must not inherit broader data simply because another subscriber activated enrichment. Incomplete scans must not silently delete resources from a previously complete client view. Unknown ownership and missing fields must remain unknown, not become invented values or false measured zeroes.

## Lifecycle and source safety

Transport close, heartbeat expiry, maximum lifetime, request deadline, and cancellation must release owned goroutines, streams, native sockets, file descriptors, subscriptions, and tracing links. Stderr is diagnostic-only and must not corrupt stdout protocol frames. The client must drain bounded diagnostics without retaining an unbounded stderr stream.

Normal cleanup is required, but cannot be guaranteed after power failure, kernel panic, forced termination, or loss of access. Reconcile stale directories on later authorized connections without deleting another session's files. Windows can prevent deleting a running executable; verify platform-specific shutdown and cleanup behavior rather than relying on Unix unlink semantics.

No privileged collector is enabled automatically. eBPF activation requires actual kernel-feature and permission checks, reviewed real programs, bounded maps/rings, loss accounting, and owned-link detach tests. Root access alone is neither a sufficient feature check nor a requirement for every probe. macOS Endpoint Security entitlements and Windows ETW elevation are separate enhanced capabilities, not implied by transient SSH execution.

## Threat and verification inventory

| Threat | Required verification |
| --- | --- |
| Malformed frame or enormous native message | Decoder bounds, short-read/write tests, allocation limits, malformed native fixtures, fuzzing |
| Stream starvation or exhausted receiver credit | Slow-reader, control-priority, window overflow, cancellation, and bounded-queue tests |
| PID or socket reuse and visibility races | Stable identity fixtures, real kernel race tests, stale-action refusal, unknown-ownership reporting |
| Temporary-path injection or artifact substitution | Adversarial names, symlinks, ownership/mode checks, wrong size/hash/signature, concurrent deployment tests |
| Permission or namespace restrictions | Unprivileged and restricted-container tests; partial metadata; no fake success or automatic escalation |
| Subscriber data leakage or unbounded retention | Sharing-isolation tests, history byte/age/count eviction, gap/resync behavior, race detector |
| Interrupted deployment or client crash | Real SSH failure injection, disconnect cleanup, noexec handling, stale reconciliation |
| Supply-chain compromise | Locked module sums, dependency/license review, vulnerability scan, pinned action revisions, generator digest checks |

Known baseline gaps: no completed security audit, dependency vulnerability assessment, platform security conformance result, privileged tracing acceptance, or failure-injection report is recorded here. CI configuration is not test evidence. Dependency upgrades, SSH behavior changes, new actions, new native integrations, and new transports require review of the affected boundary.

## Reporting

Report suspected vulnerabilities through GitHub's [private vulnerability reporting](https://github.com/omniviewdev/systems-broker/security/advisories/new) for this repository, not through a public issue. Do not post secrets or exploit payloads publicly. No dedicated security contact, response SLA, or external audit has been established.
