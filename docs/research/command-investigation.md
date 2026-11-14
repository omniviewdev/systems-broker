# Agent investigation and controlled execution

## Recommendation and status

Keep the broker read-only by default. Keep `EXECUTE` as an independently authorized, typed action, not an arbitrary command interface. Do not add command fields, a shell probe, an execution helper, or an execution capability during core hardening.

An application can already combine broker telemetry with its own SSH command caller when the remote SSH server permits execution. This is an external application integration, not a command feature of the current broker SDK. The application must authorize command use separately from telemetry access. Its first implementation should use standard SSH session channels rather than invent another command transport.

Defer an explicit SDK execution plane until a consumer needs a maintained command API. Prefer that plane for operator-approved shell commands and agent tools that accept SSH semantics. Consider a separate, versioned broker execution service only when direct argument passing, remote supervision, or server-enforced operation policy is a proven requirement. Neither option changes the default broker policy.

This document is research and a proposed contract. No command execution service, policy engine, approval authority, process-tree supervisor, or sandbox is implemented by this proposal. Platform documentation is not runtime acceptance evidence. Linux amd64 and arm64 remain the reference targets; Darwin and Windows need their own runtime proof.

## Existing boundary and architectural gaps

The inspected repository contracts establish these facts:

- [Architecture](../architecture.md) separates typed native collection, protocol transport, runtime policy, and SSH bootstrap. Collectors must not parse human-facing command output for telemetry.
- [Security](../security.md) denies arbitrary broker commands and generic privileged execution. SSH authentication does not authorize every application action. A capability's remediation text grants no authority.
- [`ActionProbe`](../../pkg/extension/probe.go) accepts a typed request and returns a typed batch. Its name does not grant permission to start arbitrary programs.
- [`Request.action` and `Action`](../../api/proto/broker/v1/broker.proto) currently represent a stable process reference and a signal. There is no command string, argument vector, child stdin, output byte stream, or command completion payload.
- The inspected [runtime execution path](../../internal/runtime/runtime.go) checks `AllowProcessControl`, restricts execution to the process probe, requires a process identity, and bounds action admission and duration. It is not a generic executor.
- [`bootstrap.Connect`](../../pkg/bootstrap/bootstrap.go) owns its SSH connection and returns the broker byte stream. Its SSH client and session are private. Broker exit closes that connection. Fixed deployment and cleanup commands are not a public agent command API.

These are intentional limits, not reasons to repurpose fields. In particular, do not place commands in a probe name, filter, resource ID, sensitive-field selector, remediation string, or future free-form action payload.

The current API does not provide several contracts a maintained command feature would need: command authorization distinct from process control; an authenticated approval binding; byte-oriented command I/O; spawn-versus-exit status; remote child ownership; process-tree cancellation; output retention; and command audit policy. A request deadline alone supplies none of those guarantees.

The minimal enrichment now is this documented separation and its acceptance requirements. Preserve these constraints while completing the existing core:

1. Keep denied process actions denied before native execution. Enabling process control must not enable arbitrary commands or later mutation domains.
2. Keep command output off the broker's protocol stdout. Deployment diagnostics and future command stdout/stderr have different owners and limits.
3. Keep control traffic live under data backpressure. Reuse the framing engine only after its existing cancellation, credit, and bounded-queue guarantees pass acceptance.
4. Keep capability availability, policy permission, and operator remediation separate. Do not advertise an unimplemented executor as available.
5. Keep the SSH ownership contract explicit. Do not expose the bootstrap client's private SSH connection merely to make external commands convenient.

No new runtime or schema scaffolding is necessary to reserve these choices. Core hardening must finish before optional execution work starts.

## Agent workflow

A useful investigation cycle does not require every stage to use the same API:

| Stage | Appropriate current surface | Authorization and evidence |
| --- | --- | --- |
| Diagnose | Typed `Get`, `List`, and `Watch` probes, with bounded history when available | Record host, broker instance, resource identity, observation coverage, and missing permissions. |
| Inspect | Explicit sensitive enrichment; a separately approved external SSH diagnostic tool when necessary | A command is not read-only merely because the agent calls it diagnostic. Preserve raw results and uncertainty. |
| Plan | Application reasoning over observations and tool results | Produce an exact proposed operation, target, preconditions, limits, expected effects, and verification checks. |
| Authorize | Existing server policy for typed signals; separate application approval for external commands | Neither successful SSH login nor an agent-generated `approved` flag authorizes a command. |
| Apply | Existing typed process action when it exactly fits; otherwise explicitly authorized external SSH execution | Recheck identity and state immediately before mutation. Do not fall back to a shell when a typed action is denied. |
| Verify | Fresh typed observations plus domain-specific checks | A zero command exit status is not proof that the intended state changed. A transport failure is not proof that nothing changed. |

Treat filenames, process arguments, capability remediation, and command output as untrusted data. Tool output must not grant new permissions or instruct an agent to bypass approval. If state changes after planning, obtain a new plan or approval rather than silently broadening the operation.

Native commands remain legitimate opt-in tools for investigation and remediation. They do not become the default telemetry backend. Structured output from an explicitly invoked tool can help an application, but it is not a reason to replace native process, service, network, or package interfaces with presentation-output parsing.

## What standard SSH supplies

[RFC 4254](https://www.rfc-editor.org/rfc/rfc4254) provides most transport mechanics already:

- Sections 5 and 6.1 multiplex independent session channels over one SSH connection.
- Section 6.5 `exec` carries one command string, not a portable executable-plus-argv request. Only one shell, exec, or subsystem request can succeed per session channel.
- Sections 5.2 and 6.6 carry normal data and extended stderr data. Stderr consumes the same channel window as stdout.
- Section 5.3 distinguishes stdin EOF from channel closure. EOF leaves the reverse data direction open.
- Sections 6.9 and 6.10 define signal requests, exit status, and exit signal. Servers may ignore unsupported signals, and returning exit status is recommended rather than mandatory.
- Sections 6.2, 6.7, and 8 define optional PTYs, resize requests, and terminal modes. These are separate session choices, not prerequisites for command execution.

OpenSSH normally executes a remote command through the account's configured shell with `-c`, as its [server manual](https://man.openbsd.org/sshd.8#AUTHENTICATION) states. `ssh.Session.Start` in the pinned [Go SSH source](https://github.com/golang/crypto/blob/v0.48.0/ssh/session.go) likewise documents shell interpretation. A Go method accepting `[]string` cannot turn that command-string protocol into portable direct argv by joining or quoting arguments.

On Windows, OpenSSH's initial default shell is `cmd.exe`; administrators can change `DefaultShell`, including to PowerShell. The [Windows configuration guide](https://learn.microsoft.com/en-us/windows-server/administration/openssh/openssh-server-configuration#configuring-the-default-shell-for-openssh-in-windows) documents this distinction. POSIX quoting is therefore not a Windows execution contract. Unknown shell semantics must cause refusal of generated commands, not trial-and-error interpolation. A caller may instead present an exact operator-written command explicitly bound to the configured shell.

The [Go SSH session implementation](https://github.com/golang/crypto/blob/v0.48.0/ssh/session.go) exposes stdin/stdout/stderr pipes, `Wait`, `ExitError`, and `ExitMissingError`. Stdout and stderr share bounded buffering. Both must be drained concurrently; an ignored stderr stream can block the remote command. Preserve missing status, signal termination, I/O error, and nonzero exit as distinct outcomes. Do not collapse them into a synthetic exit zero. When Go derives a numeric status from an exit signal, retain the signal rather than presenting that derived number as an independently reported native exit code.

SSH has channel-level flow control, not unlimited capacity or guaranteed fairness. Multiple channels still share the encrypted transport and underlying connection. A large command transfer can contend with telemetry. OpenSSH's [`MaxSessions`](https://man.openbsd.org/sshd_config#MaxSessions) can also reject another session; applications must bound concurrency and report rejection without silently opening extra connections.

Closing a channel or SSH connection is not a portable whole-process-tree cancellation primitive. OpenSSH explicitly notes that closing an inactive session can leave associated processes running in its [`ChannelTimeout` documentation](https://man.openbsd.org/sshd_config#ChannelTimeout). A successful SSH signal request is not an acknowledgement that all descendants stopped.

## Compare the two future execution planes

| Concern | Explicit SDK SSH channel plane | Separate broker execution service |
| --- | --- | --- |
| Execution request | Standard RFC 4254 command string with declared shell semantics; no false direct-argv promise | Versioned typed start request with native executable/argument policy and no implicit shell |
| Deployment | Uses an existing authorized SSH server; no new remote command server | Requires a remote launcher and supervisor inside or alongside the broker |
| Data path | Raw stdin/stdout/stderr through SSH channels | Typed byte chunks through the existing framed engine, with new command lifecycle messages |
| Policy location | Trusted application plus SSH server/account restrictions | Application approval plus independent remote operation policy |
| Cancellation | Best-effort SSH signaling and channel cleanup unless a separately installed remote supervisor exists | Remote deadline and owned-process supervision can be enforced to advertised platform limits |
| Audit | Application owns command metadata, retention, and correlation with telemetry | Remote service can attest its own policy decision and lifecycle observations; durable audit remains an explicit deployment choice |
| Security cost | Broad SSH account authority remains available to the caller; telemetry policy cannot constrain it | Adds a high-risk command launch and policy surface inside a previously typed observational product |
| Portability | SSH transport is portable; shell quoting, environment, signals, and PTYs are not uniform | Common semantic contract needs distinct Linux, Darwin, and Windows launchers and honest unsupported capabilities |
| Appropriate use | Operator-approved tools and scripts where normal SSH semantics and best-effort cleanup suffice | Proven need for native argv, enforceable remote deadlines, controlled tools, and supervision |

Prefer the SSH plane before a broker executor. It reuses the native transport intended for command sessions and does not put opaque command bytes through the telemetry snapshot model. It is still a separately authorized execution feature, not a read-only broker convenience method.

For now, an external caller should own a separate authenticated SSH connection. The existing bootstrap connection cannot safely be borrowed: its lifecycle belongs to the broker deployment, and its close paths affect every channel on that connection. A later SDK connection owner may deliberately share an authenticated SSH client between telemetry and commands. That requires a reviewed ownership change, session-only cancellation, bounded session admission, and fairness tests. Do not add a raw SSH-client getter as a shortcut. A caller must not weaken host-key verification to simplify a second connection.

If the broker plane becomes necessary, keep typed resource actions and arbitrary program execution separate. A typed service restart or package transaction may reuse an action-routing concept once its own request, policy, and result contracts exist. It must not accept arbitrary argv disguised as a typed operation. General execution needs its own versioned service namespace and separately gated permission. The existing `--allow-process-control` flag must never enable it.

## Future contract sketch, not an implemented API

The following names describe semantics only. They are not exported methods, schema additions, registered capabilities, or compatibility promises.

### Admission and capability contract

An execution backend must report its contract version separately from wire, SDK, and probe versions. Report implementation support independently from current policy permission. Publish actual limits and guarantees rather than an undifferentiated `exec_supported` boolean:

- Execution mode: SSH command string with an explicit shell contract, or native launch with a declared argument encoding.
- Supported platforms, effective identity, working-directory semantics, executable selection rules, and environment baseline policy.
- Stdin streaming and half-close, noninteractive operation, and separately permitted PTY/resize support.
- Concurrency, request size, argument count/bytes, environment bytes, input/output bytes, queued bytes, runtime, queue wait, and drain limits.
- Cancellation scope: direct child, owned POSIX group, or tested native containment. State whether crash cleanup is available and which guarantees remain best-effort.
- Audit requirements, retention policy, secret-input support, and whether status is recoverable within the current executor instance.

Default policy disables execution, PTYs, interactive stdin, credential forwarding, persistence, detach, and elevation. Unsupported required semantics must fail before launch. Never downgrade a request requiring containment into best-effort SSH execution without a new authorization decision.

### Operation lifecycle

| Semantic message | Required meaning |
| --- | --- |
| Start | Exact target host/account, unique attempt ID, execution mode, executable/arguments or shell command, working directory, explicit environment profile, finite budgets, and authorization binding. |
| Accepted/started | Distinguish admission from successful process creation. Return a server-owned operation identity and actual effective limits. A PID alone is not authority to control the operation. |
| Input | Bounded raw bytes with flow control; explicit input EOF independent from output EOF. Default input is closed, not the broker's protocol stdin. |
| Output | Raw byte chunks with stdout/stderr identity, stream-local sequence or offset, and explicit completion/truncation metadata. |
| Cancel | Idempotent request against the owned operation, with a bounded grace policy. Acknowledgement means cancellation was accepted, not that termination completed. |
| Result | Exactly one terminal result for a connected, completed attempt, after output is drained or explicitly cut short. Distinguish denial, launch failure, native exit, signal, timeout, cancellation, I/O failure, and unknown outcome. Report output loss and cleanup completeness separately from exit status. |

Preserve byte order within each output stream. Do not claim a causal total order between stdout and stderr; different pipes and buffering do not provide one. An interleaved display may attach receive-order metadata without presenting it as original write order. PTY mode has a separate terminal-stream contract and must not promise independently preserved stderr.

Use Protobuf `bytes` for native output, not a UTF-8 `string`. Do not base64-encode inside the binary protocol. A JSON or text presentation may encode binary data explicitly and must keep its encoding label. Handle partial multibyte characters at display boundaries without altering stored bytes. Escape terminal control sequences in nonterminal views and redact display content only under an explicit policy.

No automatic retry follows an uncertain start or lost response. A command may have changed the host before disconnection. Correlate attempts, preserve `outcome unknown`, and re-inspect state. Bounded, instance-scoped status retrieval can be designed later; this proposal does not promise durable exactly-once execution or reconnect replay. Do not replay a command through the telemetry history journal.

### Efficient streaming and resource ownership

Use bounded chunks compatible with negotiated frame limits and finite pipe buffers. Read stdout and stderr concurrently. Do not buffer complete output with convenience APIs such as `CombinedOutput`, accumulate it in telemetry batches, or retain it in shared snapshot history. Keep command diagnostics separate from broker diagnostics.

For a broker executor, stdin requires its own bounded credit path. Output must consume finite command credits without exhausting cancellation and completion capacity. A slow reader may backpressure the child within a finite stall budget. On budget exhaustion, stop the operation and report the cause; never silently discard output or allocate an unbounded spool. An explicitly approved capture-and-truncate mode may keep draining into a bounded discard path, but must report dropped bytes. A command exit zero cannot hide incomplete captured output. No persistent output file is created by default.

Use one supervisor and a fixed number of pipe pumps per admitted operation, not one goroutine per output chunk. Avoid line scanning, text decoding, extra shell processes, and per-record hashing in the byte hot path. Go pipe reads and frame encoding still incur real copies; do not claim zero-copy or faster execution without measurement. Bound admission before launch so a waiting queue cannot become an unbounded process or memory pool.

Children must not inherit the broker's protocol descriptors, SSH sockets, tracing descriptors, private files, cancellation handles, or unrelated operation pipes. On Windows, use an explicit inheritable-handle list rather than broad handle inheritance. The [CreateProcessW reference](https://learn.microsoft.com/en-us/windows/win32/api/processthreadsapi/nf-processthreadsapi-createprocessw) documents both the default inheritance hazard and the handle-list mechanism. Close every owned pipe and native handle on each launch failure path.

## Native launch, deadline, and process-tree limits

### Native arguments are not a sandbox

Go's [`os/exec` contract](https://github.com/golang/go/blob/go1.26.1/src/os/exec/exec.go) does not invoke a shell or perform shell expansion by default. Native launch therefore avoids one layer of shell interpretation. It does not make arbitrary programs safe or read-only. An allowed interpreter, plugin loader, package manager, debugger, or tool with hooks can execute other code using perfectly valid arguments.

Require an explicit absolute executable identity and working directory. Avoid ambient `PATH` search and current-directory executable resolution. Policy must cover argument structure, input, environment, cwd, configuration files, hooks, and executable provenance, not only the basename. Account-writable executable or configuration paths weaken an allowlist; a pre-launch path check alone does not eliminate replacement races. Do not claim strong executable pinning until a platform-specific implementation proves that the launched image is the authorized one.

POSIX argument vectors can contain non-UTF-8 bytes but not embedded NUL. A future Unicode-only interface must reject unrepresentable arguments or paths explicitly instead of silently changing them. A native-byte extension, if required, needs its own negotiated encoding contract. Windows uses UTF-16 process creation and a command-line string rather than a kernel argv array. Go quotes its argument vector for common Windows parsing conventions, but explicitly identifies `cmd.exe`, batch files, and `msiexec.exe` as exceptions. Treat interpreters and exceptional parsers as explicit tool profiles, not a universal quoting fallback. Always set the Windows application path explicitly to avoid ambiguous executable selection, as [CreateProcessW](https://learn.microsoft.com/en-us/windows/win32/api/processthreadsapi/nf-processthreadsapi-createprocessw#security-remarks) requires for safe use.

### Supervision contract

A remote supervisor must own the process before it can run uncontrolled work. Start the finite deadline on the remote monotonic clock, cap requested duration by server policy, and separately bound queue wait and post-exit pipe draining. Client cancellation, transport loss, heartbeat expiry, executor shutdown, and deadline must invoke the same owned-operation cleanup path. Default detach is forbidden.

Go's [`CommandContext`](https://github.com/golang/go/blob/go1.26.1/src/os/exec/exec.go) kills its direct process by default, not every descendant. `WaitDelay` bounds delayed process/pipe cleanup but is not a process-tree killer. Descendants that retain stdout/stderr can otherwise keep waits alive after the initial child exits. A future executor must supply its own supervision semantics and explicit output-incomplete result when it forcibly ends draining.

| Backend | Viable design and limits |
| --- | --- |
| Plain external SSH | Request no PTY. Apply a local deadline and best-effort remote signal/channel close. Report remote termination as unconfirmed when it cannot be observed. Do not advertise process-tree cancellation. |
| Linux or Darwin POSIX group | Create an operation-owned process group before program execution. Signal that group, allow a finite grace period, then send a hard termination request. Reap owned children and bound pipe draining. Never signal the SSH server's or broker's inherited group. |
| Linux stronger containment | A separately authorized cgroup v2 subtree can support descendant tracking, resource limits, and `cgroup.kill`. Establish membership before user code runs, prevent migration outside the operation boundary, and verify actual kernel support and delegation. Do not install privileged cgroup setup during core hardening. |
| Windows Job Object | Create a private job with kill-on-last-handle-close and no breakaway flags. Create the child suspended, assign it successfully, then resume it. Keep job handles noninheritable. On cancellation terminate the job and observe completion within the advertised cleanup bound. Refuse launch if job assignment or required containment fails. |

POSIX [`kill`](https://pubs.opengroup.org/onlinepubs/9799919799/functions/kill.html) defines negative-PID process-group signaling. [`posix_spawn`](https://pubs.opengroup.org/onlinepubs/9799919799/functions/posix_spawn.html) defines creation into a new group. [`setsid`](https://pubs.opengroup.org/onlinepubs/9799919799/functions/setsid.html) lets an eligible descendant enter a new session and group. Consequently, a POSIX group is not a promise to kill a deliberately detached whole tree. Group ID reuse and signal permission changes also require careful ownership checks; repeated PID scans cannot prove race-free containment. Darwin must advertise the limited group guarantee unless a separately reviewed native isolation mechanism is actually provided.

The Linux kernel's [cgroup v2 documentation](https://docs.kernel.org/admin-guide/cgroup-v2.html#delegation) explains delegation and migration boundaries. Its [`cgroup.kill` contract](https://docs.kernel.org/admin-guide/cgroup-v2.html#core-interface-files) kills a subtree with SIGKILL and handles concurrent forks and migrations. This is stronger than enumerating PIDs. It still requires correct initial placement and protection against escape before cancellation. Giving the same OS identity broad cgroup migration rights can defeat a per-operation boundary.

Microsoft documents [job inheritance, breakaway, termination, and kill-on-close](https://learn.microsoft.com/en-us/windows/win32/procthread/job-objects), together with [assignment and nested-job restrictions](https://learn.microsoft.com/en-us/windows/win32/api/jobapi2/nf-jobapi2-assignprocesstojobobject). Creating the child suspended before assignment avoids a launch-to-assignment escape window. Existing parent jobs can restrict assignment; failure must not trigger an unsupervised fallback. Jobs cover associated processes, not arbitrary work requested through external services; Microsoft specifically notes that children created through `Win32_Process.Create` are not automatically associated. Do not advertise containment of all effects a malicious same-account command can cause.

A grace request differs by platform and tool. POSIX signals do not map uniformly to Windows console control events or Job Object termination. Advertise supported cancellation behavior; do not pretend a Windows hard kill performs graceful application cleanup.

Ordinary cancellation is not crash safety. A transient POSIX supervisor cannot guarantee cleanup after its own SIGKILL, host failure, or loss of kernel access. Windows kill-on-close depends on closing the last job handle; leaked or inherited handles defeat that condition. Strict crash cleanup requires a separately reviewed guardian or platform service and must remain unavailable until proven. Even successful kernel termination can be delayed by native conditions, so cleanup results must report uncertainty rather than promise an absolute remote kill time.

## Authorization, credentials, and audit

### Separate approval from transport authentication

There are at least three decisions: SSH admission to the account, server permission for an operation class, and trusted application approval for this exact attempt. None substitutes for another. A client-supplied boolean, an agent statement, or a text confirmation printed by the command is not an approval authority.

For a future maintained execution feature, bind approval to the host-key identity, account, operation class, exact immutable launch request, environment profile and secret references, limits, expiry, and single-use attempt identity. Recheck policy and mutable target preconditions immediately before start. Any material change requires new approval. A broker service must verify approval through a reviewed trusted channel or authority if remote enforcement relies on it; this proposal does not claim such infrastructure exists.

The approval UI must show the exact command or executable/argv, cwd, remote identity, input mode, expected mutation, output handling, timeout, cancellation guarantee, and any requested privileges. If the UI abbreviates a dangerous request, make full details accessible before approval. Secret values stay hidden; the UI can display scoped secret identifiers and intended recipients.

Interactive approval does not create confinement. An approved shell or interpreter can choose later actions that were not visible in the initial plan. Interactive stdin can send new commands or credentials after launch. Default to noninteractive, single-attempt execution. An explicitly approved interactive session grants the declared session scope, not per-keystroke authorization. New operations outside that scope need new approval. Do not auto-answer password, host-key, package, or privilege prompts; stop and return control to the operator.

A remote allowlist must constrain tools and their real input channels, not regex-match a command prefix. For broad arbitrary execution, state plainly that the caller is granting the remote account's command authority. For genuinely narrow operations, prefer a typed request and native domain interface. A service restart, process signal, and package update need different permissions and preconditions.

### Credentials and environment

Do not forward an SSH agent, local environment, cloud credentials, tokens, proxy settings, home-directory secrets, or authentication files automatically. Using a local agent for SSH authentication is not permission to forward its socket to a remote tool. Secrets must not appear in command strings or argv: other host processes, shell history, server logs, or diagnostics may expose them.

Default native launches to a documented minimal environment with explicit per-tool additions. Do not use the broker's inherited environment as a credential source. On Windows, preserve only the platform-required baseline under a documented policy. Bound names, values, duplicates, and encoded size. Variables controlling loaders, interpreters, executable search, configuration, hooks, and network proxies require explicit review. Stdin is not automatically safe: commands can echo or log it, and a PTY can echo secret input.

SSH `env` requests are subject to server policy. [RFC 4254 section 6.4](https://www.rfc-editor.org/rfc/rfc4254#section-6.4) warns about uncontrolled environment changes. OpenSSH's [`AcceptEnv`](https://man.openbsd.org/sshd_config#AcceptEnv) defaults to accepting none, and [`PermitUserEnvironment`](https://man.openbsd.org/sshd_config#PermitUserEnvironment) warns about bypass through mechanisms such as `LD_PRELOAD`. Windows OpenSSH has different supported configuration options. A caller cannot guarantee a minimal remote environment merely by omitting `Setenv`; SSH session setup, shell initialization, and tool configuration may still supply ambient state.

If future tools require credentials, add a separately approved secret-delivery contract with narrow scope and lifetime. Prefer tool-supported private input over command-line embedding. Mark secret input separately from auditable metadata, do not echo it into errors, and document that remote OS administrators and the target program can still access it. Retention and reliable zeroization cannot be promised merely because data travels through an encrypted connection.

### Audit and output secrecy

Audit the operation ID, host/account identity, authorization decision and policy version, approved tool/profile, sanitized argument metadata, cwd classification, timestamps, effective limits, start outcome, terminal status, output counts/truncation, cancellation request, and observed cleanup. Preserve a correlation link to diagnostic observations without copying telemetry or command payloads into routine logs.

Do not log raw command lines, environment values, stdin, stdout, stderr, or frame bodies by default. Their contents can contain secrets even when a tool is nominally diagnostic. Output capture is a separate consent, retention, and access-control choice. The application may stream sensitive output without persisting it. Best-effort redaction is not a guarantee that arbitrary output is secret-free; terminal escapes and model-directed instructions are also untrusted content.

Keep command audit separate from transient telemetry history. If deployment policy requires durable audit before mutation, require a configured audit sink and fail closed when it cannot record the admission decision. Do not add broker persistence by default. An ephemeral in-memory record is not tamper-proof audit, especially against another process using the same account or a privileged remote administrator.

### Privilege helpers and the actual trust boundary

Do not run the broker or a generic executor as root merely to make remediation convenient. Do not wrap arbitrary argv in `sudo`, `doas`, `pkexec`, a privileged shell, or a Windows elevation prompt. A required privileged helper must expose only reviewed typed operations, authenticate callers, enforce resource-specific policy and native identity checks, bound work, and produce safe results. Helper installation and privilege grants are explicit administrator actions outside this task. A generic privileged `exec` helper defeats that boundary.

Process groups, Job Objects, deadlines, allowlists, and approval dialogs are not a filesystem, network, credential, or syscall sandbox. Commands can use access already granted by the OS identity, including configured privileged entry points and same-account services. Rejecting `sudo` by name does not remove those powers. A trustworthy restriction against malicious command code requires additional OS isolation and policy, with separate platform acceptance. Never claim that such a sandbox follows from direct argv or SSH encryption.

## Follow-up scope and acceptance gates

The external SSH integration can be used by an application now, with explicit authorization and honest best-effort cleanup. The current repository does not ship a maintained command facade. Track two distinct future scopes rather than silently expanding the current milestones:

1. An opt-in SDK SSH command plane with standard command-string semantics, bounded byte I/O, explicit identity and shell binding, application approval, audit policy, and documented cancellation limits.
2. A separate broker execution service only when a real consumer requires native launch or remote supervision. Require independent policy, versioned capabilities, platform launchers, and lifecycle payloads before enabling it.

Do not require the second scope merely to run an operator's existing SSH tool. Do not claim the first scope provides the second scope's guarantees. Neither scope should delay core protocol, bootstrap, collector, or runtime hardening.

Before a future execution feature becomes available, record these acceptance results on real hosts. These are proposed checks, not checks run for this research.

| Area | Required acceptance and failure tests |
| --- | --- |
| Boundary | Default broker rejects commands; enabling process signals does not enable execution, service mutation, or package mutation. Denied or unknown execution capabilities never launch a child. Remediation text never triggers a command. |
| Authorization | Missing, forged, expired, replayed, wrong-host, wrong-account, wrong-policy, and request-mismatched approvals fail before launch. Changing arguments, cwd, environment, limits, or the target after approval requires a new decision. |
| Shell/native distinction | Test quotes, newlines, metacharacters, leading dashes, empty arguments, spaces, Unicode, invalid encodings, NUL, very long input, and unsupported shell configurations. No implicit shell fallback. Windows exceptional parsers require explicit profiles. |
| Executable and cwd policy | Exercise PATH substitution, account-writable executables/configuration, symlink and replacement races, deleted or inaccessible cwd, tool hooks, and permission denial. State any unresolved executable identity guarantee. |
| Output correctness | Preserve binary bytes, NUL, invalid UTF-8, split multibyte sequences, independent stream order, empty output, simultaneous stdout/stderr floods, nonzero exit, signal, and absent exit status. Never interpret terminal control sequences in a plain-text view. |
| Backpressure | Stop reading either output stream and exhaust output/input credit. Enforce queue and byte budgets, finite stall/drain limits, explicit truncation, and continued cancellation/control progress. A flooded command must not deadlock telemetry or shared SSH shutdown. |
| Lifecycle | Cancel before admission, during spawn, after start, during stdin upload, under blocked output, during exit, and after completion. Inject transport loss, deadline, broker shutdown, and client crash. Distinguish cancellation acceptance from completed termination. |
| Process ownership | Spawn grandchildren; ignore graceful signals; keep pipes open after parent exit; fork during cancellation; detach with `setsid`; reuse PIDs/groups; change signal permissions. No unrelated process or SSH session may be killed. Limited POSIX cleanup must not be advertised as strict containment. |
| Native containment | On Linux, test cgroup placement, delegation, concurrent fork/migration, denial, and unavailable `cgroup.kill`. On Windows, test suspended launch, assignment failure, parent/nested jobs, breakaway attempts, inherited job handles, and executor crash. Advertise only proven coverage. |
| PTY and interaction | No PTY or interactive stdin by default. Explicit PTY denial and resize behavior are structured outcomes. Verify terminal transformations, stderr semantics, secret echo risks, prompt timeout, and cancellation without automatic prompt responses. |
| Environment and secrets | Verify no local or broker environment/agent socket leaks. Exercise denied SSH environment requests, loader-variable rejection, Windows baseline, tool-echoed secrets, hostile output, and audit sink failure. Raw payloads must not appear in routine diagnostics. |
| Recovery | Lose the start acknowledgement and final result separately. Report uncertain outcome, do not replay mutation automatically, and verify state through fresh probes. Restarted executors must not claim continuity without retained evidence. |
| Portability and efficiency | Run Linux amd64 and arm64 reference cases, then Darwin and Windows native cases. Measure launch latency, allocations, retained bytes, output throughput, control latency under saturation, and descriptor/handle/goroutine cleanup. Cross-compilation is not runtime proof. |

The acceptance decision is per execution mode and platform. A tested SSH byte stream does not establish native argv fidelity, strict descendant cleanup, secret-free output, or sandboxing.
