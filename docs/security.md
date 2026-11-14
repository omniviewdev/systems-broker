# Security model

## Release status

This is an in-progress systems broker, not an audited production security boundary. The controls below are required design and review criteria. Their presence in this document does not certify implementation or test results. [Milestone acceptance](implementation-plan.md) tracks the evidence needed before release. Do not expose a development broker to untrusted clients or grant extra privileges merely to bypass a capability failure.

## Trust boundaries

SSH authenticates an OS session and protects transport confidentiality and integrity. The SSH server and remote OS can observe or alter the broker's execution and telemetry. The client trusts its local executable, artifact manifest trust policy, signing keys when used, and host-key database. Host-key verification is mandatory; silently accepting unknown keys or using an insecure callback is not an acceptable default.

The broker runs as the authenticated remote account. OS permissions remain the upper bound on access. A successful SSH login does not authorize all application operations. The broker must independently authorize each typed action and default to read-only observation. There is no second password scheme for stdio. Future non-SSH transports require a separate security review.

The byte-stream peer, requests, filters, native responses, resource names, filenames, and remote discovery results are untrusted inputs. Even an authenticated peer can exhaust resources or send malformed frames. A compromised kernel cannot provide trustworthy telemetry; this broker does not attempt to attest a hostile remote OS.

## Default policy and sensitive fields

- Do not open a network listener, install a daemon, elevate privileges, or allocate a PTY by default.
- Do not expose arbitrary commands, arbitrary filesystem reads, dynamic library loading, or a generic privileged execution API.
- Keep typed process-control and exact systemd unit/action grants independent, explicit, and disabled by default. A client flag cannot raise OS privileges or override broker policy. Native job submission is not completion; cancellation and transport loss never authorize automatic retries.
- Do not collect environment variables, credentials, authentication material, or sensitive logs by default.
- Treat arguments, executable paths, account home directories, endpoints, process associations, and service details as sensitive host information. Request expensive or sensitive enrichment explicitly and avoid copying it into diagnostics.
- Keep event history transient and bounded. Persistence by a client is a separate consent and retention decision. Do not log raw frame bodies, private keys, signed manifest secrets, or potentially secret process arguments during failures.

Process actions must check a complete stable identity, not only PID, immediately before acting. Linux pidfds are preferred where available because a separate identity check followed by a PID-based signal remains vulnerable to reuse. If equivalent identity protection cannot be established, report unsupported or stale identity rather than claiming race-free control.

## SSH bootstrap and executable integrity

Artifact selection must accept only supported platform and architecture identifiers and safe artifact basenames. A manifest must carry SHA-256, size, version, protocol range, and build metadata. Validate bounds and protocol compatibility before upload. A digest proves integrity relative to a manifest; an attacker who replaces both can defeat an unsigned manifest. Obtain manifests through a trusted channel or verify a detached Ed25519 signature with a separately trusted public key. Verification covers the exact manifest bytes, not reserialized JSON. Signature verification does not make an untrusted release author trustworthy.

Use a private, unpredictable temporary directory owned by the SSH account. Reject path traversal, unexpected symlinks, writable-by-other-user executable placement, and ambiguous ownership. Transfer through a bounded channel and verify size and hash before execution. Apply restrictive directory and executable permissions on POSIX. Windows needs native ACL and executable-lifetime validation; POSIX permission strings do not prove Windows isolation.

SSH exec may invoke the account's configured shell. Restrict bootstrap to fixed operations with correctly quoted data and validated paths. Do not interpolate remote discovery output as commands. Shell use is limited to controlled deployment; no collector may parse `ps`, `ss`, `ip`, `netstat`, `systemctl`, PowerShell, or similar presentation output. A noexec fallback must preserve the same isolation and integrity checks, not bypass permission policy.

Caching is opt-in and content-addressed. Cached executables require hash revalidation, ownership checks, concurrency control, a storage budget, and explicit cleanup policy. Strict ephemeral mode must not silently enable persistent cache state.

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

The repository is private during development. Report suspected vulnerabilities through the repository's private security advisory mechanism when enabled, or directly to repository maintainers through an existing private channel. Do not post secrets or exploit payloads publicly. No dedicated security contact, response SLA, or external audit has been established.
