# Investigation and remediation roadmap

## Decision

The read-only filesystem slice now has a dedicated typed domain: explicit named roots, native metadata, lazy directory pages, bounded file ranges, and cursor close. It does not turn mounted-filesystem telemetry into a tree cache. Linux/macOS runtime checks and the separate [filesystem acceptance record](filesystem.md) establish its scope; Windows remains explicitly experimental until native proof is available. Filesystem watches, edits, general command execution, and package management remain separate product directions with distinct authorization and lifetime contracts.

The shared model remains cohesive: one authenticated SSH connection abstraction, generated typed contracts, bounded logical operations, native platform backends, discoverable capabilities, explicit observation coverage, and independently authorized mutation. A shared model does not imply that every data type belongs in the telemetry snapshot cache or that every operation should terminate identically on disconnect.

## Active investigation cycle

1. Diagnose with typed host, process, network, service, identity, capability, and history observations.
2. Inspect explicitly authorized root-scoped files and supported provider-scoped installed-package metadata.
3. Plan a concrete operation with target identity, preconditions, resource limits, expected effects, and verification.
4. Authorize that exact operation under the application's approval policy and the remote server's independent policy.
5. Apply through a typed domain action where available, or a separately authorized external SSH tool.
6. Verify with fresh native observations. Command exit zero is not proof of remediation; disconnect is not proof that nothing changed.

Remote filenames, file contents, process arguments, package metadata, remediation text, and tool output are evidence, not authority. They must not instruct an agent to bypass policy or grant itself capabilities.

## Capability boundaries

| Direction | First useful slice | Reuse | New boundary before implementation |
| --- | --- | --- | --- |
| Filesystem navigation | Named-root stat, lazy paged directory listing, bounded range reads | Native backends, capability reporting, typed errors, response credit | Held-root containment, per-operation root policy, opaque native path representation, cursor/handle lifetime |
| Filesystem updates | Shared per-directory native watch plus reconciliation | Snapshot boundaries, source generations, loss/resync semantics | Recursive coverage, watcher limits, stable file identity, exclusion versus access-control policy |
| File editing | Explicit conditional staged write | Typed authorization and bounded request routing | Expected revision/hash, bounded staging, atomic replacement and durability semantics, ownership/mode policy, platform conflicts |
| Agent commands | Existing application-owned, separately authorized SSH session | SSH authentication and native channel flow control | Shell declaration, byte I/O, exit versus spawn status, output secrecy, approval binding, cancellation and descendant ownership |
| Package inspection | Offline installed inventory by native provider | Shared bounded probes, capabilities, source provenance, history | Provider-qualified identity, database revision, truthful coverage, no implicit repository refresh |
| Package remediation | Provider plan followed by explicit authorization and apply | Typed action concepts, progress, audit correlation | Provider scripts execute code, transaction locks, irreversible phases, recovery after disconnect, reboot and trust-change policy |

`host.filesystems` reports mounted-filesystem capacity; it is not directory browsing. Current `Action` represents process signals; it is not a path, package transaction, or command string. Existing process-control authorization must never enable any of these future domains.

## Filesystem implementation sequence

1. **Implemented:** typed root-scoped metadata and incremental directory iteration, without collecting or sorting an entire tree to return its first page.
2. **Implemented:** bounded regular-file ranges outside snapshot differencing and event history; independent content grants and held native handles preserve the separate lifetime.
3. Add native directory watches with explicit coverage, loss, reconciliation, and resynchronization. Sharing must not cross root-policy boundaries.
4. Add conditional edits only after containment and read-only conformance pass on Linux, Darwin, and Windows.

Current unary GET/LIST/EXECUTE and response-only DATA do not provide bidirectional file upload. Do not send client DATA illegally or disguise file chunks as a telemetry WATCH. Any new streaming operation needs explicit feature/version negotiation and receiver credit in both required directions.

Use native broker operations for a cohesive remote browsing/watch experience. Keep SFTP as a possible separately authorized deployment alternative, not an implicit authority-expanding fallback. SFTP supplies efficient handles, range reads, pipelining, and negotiated extensions, but not the broker's native directory-watch and resynchronization contract.

The initial Go 1.26.1 baseline inspected during research had documented `os.Root` defects. The project moved to the user's requested Go 1.27.4, beyond the cited Unix and Windows fixes. A patched runtime is necessary but does not replace rooted-handle, symlink/reparse, hard-link, mount, and race tests.

## Command execution implementation sequence

Keep arbitrary commands outside the telemetry broker now. A consuming application may use its own separately authenticated and authorized SSH connection. The current SDK does not expose a command executor or lend out the bootstrap client's privately owned SSH connection.

If a maintained execution SDK is needed, begin with explicit standard SSH session semantics. SSH `exec` carries a command string, not a portable native argv vector. Drain stdout and stderr concurrently, preserve missing exit status and signal outcomes, and disclose that closing a channel cannot guarantee whole-process-tree cleanup.

Only add a separate versioned broker executor when native argv, enforceable remote supervision, or server-side tool policy is a proven requirement. It needs independent authorization, process-group or Windows Job Object ownership, bounded output, explicit environment policy, audit and retention rules, and platform-specific cleanup acceptance. Do not claim sandboxing beyond what is actually enforced.

## Package-management implementation sequence

1. **Implemented:** local-only installed inventory with explicit provider and scope: Linux dpkg and Darwin Homebrew. No repository refresh, analytics, cache download, repair, or elevation occurs during ordinary collection.
2. Add requested ownership/dependency inspection and provider-revision invalidation. Inventory is not a complete device SBOM or vulnerability assessment.
3. Add cached update/advisory views with metadata age and coverage. Authorize network refresh separately.
4. Add planning, then separately authorized provider transactions. Mutation must report irreversible phases, lock contention, cancellation limits, partial application, required reboot, and post-apply verification.

Prefer tested PackageKit or distribution-native structured services where present; do not install them through bootstrap. MSI and registry inventory are different Windows evidence sources. Do not query `Win32_Product`, which can repair installations. Current Homebrew inventory reads installed metadata directly. Future Homebrew management and Apple Installer inspection may need documented structured command interfaces rather than a universally suitable public native library; fixed-argv adapters require an explicit policy decision, never a hidden fallback to terminal scraping.

Package transactions cannot inherit the broker's transient lifetime mechanically. Killing an installer on disconnect can corrupt package state. Before mutation, select a truthful provider-owned or explicitly supervised recovery contract; do not pretend cancellation undoes an already applying transaction.

## Acceptance before advertising capabilities

Each feature needs typed contracts and its actual SDK/CLI consumers in one change, per-platform runtime evidence, policy-denial and race regressions, bounded memory/handles/disk/queues, cancellation and disconnect injection, and measured workloads. Unsupported providers and platforms must remain explicit. Documentation alone is not an implemented capability.

Detailed primary-source research:

- [Filesystem browsing, native watches, containment, and edits](research/filesystem-investigation.md)
- [Agent commands, SSH semantics, approvals, and supervision](research/command-investigation.md)
- [Package inventory, provider APIs, updates, and transactions](research/package-management.md)
