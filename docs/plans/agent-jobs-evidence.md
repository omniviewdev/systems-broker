# Host-local operations, receipts, and agent evidence

Status: implementation plan, not implemented APIs. Source baseline: `73bb8dc57233fa9911252942aeff5bc6414cd0b8`. All new types, states, limits, and surfaces below are proposed unless explicitly identified as current. This plan makes no host changes and reports no newly run acceptance or performance checks.

## 1. Decision and scope

Build a bounded typed operation lifecycle and an evidence-first SDK investigation layer. Do not build another generic shell API, durable fleet controller, or root administration daemon. A common lifecycle supplies identity, admission, observation, and truthful receipts; each native domain still defines its own plan, authority, conflict semantics, irreversible boundary, and verification.

Keep the ownership decisions in [server-management architecture](../server-management-architecture.md):

- Broker owns local native facts, capability and coverage declarations, independent grants, native permission checks, target revalidation, resource accounting, typed submission, and observed outcomes.
- SDK owns transport, immutable reconstruction, bounded queries and joins, derived relations, recording adapters, and operation-observation ergonomics.
- Console and IDE own presentation, local convenience defaults, plan review, and approval interaction. Neither collects native host data independently.
- An application or fleet orchestrator owns durable incidents, target enrollment and credentials, approvals, deployment/cohort history, canaries, schedules, distributed coordination, and audit retention.
- Native providers or an explicitly deployed durable action owner own work that must survive the transient Broker. Such an owner is not installed implicitly by this plan.

Package, filesystem, diagnostics, and provider plans should reference this lifecycle semantically. Their request payloads, native algorithms, and capabilities remain domain-owned. This document does not change those plans or claim their proposed collectors and mutations already exist. Central advisory databases, fleet vulnerability matching, multi-host scheduling, and UI approval services stay outside Broker.

### 1.1 Delivered baseline to retain

| Current surface | Actual contract | Not supplied today |
| --- | --- | --- |
| `Client.Call`, `Watch`, `Subscription.Recv` / `RecvBatch` | Typed bounded observations; ordered delivery; `RecvBatch` drains at most eight available frames. | A cross-domain atomic snapshot, durable incident store, or automatic inventory assembly. |
| `View.Apply`, `Snapshot`, `ResumeToken` | Input and output protobuf cloning; replacement snapshot commits at `SNAPSHOT_END`; instance/source-qualified continuity. | Immutable incremental projection handles or cross-host history. |
| `ServiceInspect` / `ServiceExecute` | Exact loaded Linux systemd system-manager `.service`; separate START/STOP/RESTART/RELOAD grants; manager/bus lifetime checks; submission, job, native result, and after-state remain separate. | Unit-state CAS, durable receipts, an approval verifier, request deduplication, CancelJob, or rollback. |
| Typed process `EXECUTE` | Independently enabled Linux pidfd signal using full `ProcessRef`; native signals 1–64. | PID-only fallback, service restart, automatic stronger signal, or proof that an accepted signal caused exit. |
| Filesystem roots/stat/list/read/close | Explicit held roots, native names, lazy native-order pages, bounded regular-file ranges, separate content permission. | Edits, watches, recursive usage scans, validators, commands, or implicit SDK/remote roots. |
| Package/service observation | Linux dpkg and Darwin Homebrew installed metadata; Linux systemd, partial Darwin launchd, Windows SCM observation. | Package writes, Homebrew transactions, generic launchd control, or Windows service control. |
| Runtime history | Per-group in-memory defaults: 1,024 batches, 512 KiB, one minute; source-local sequences/generations. | Pre-connection incidents, operation audit, or continuity across a Broker restart. |

The native filesystem baseline is delivered, not a future phase. Windows filesystem runtime acceptance remains experimental. Console-only local Home defaults do not change deny-by-default SDK, Broker, or remote policy. Read the earlier [filesystem investigation](../research/filesystem-investigation.md) and [command investigation](../research/command-investigation.md) as design snapshots alongside [current filesystem](../filesystem.md), not as current RPC inventories.

### 1.2 Source interfaces inspected

The implementation cut points are [broker schema](../../api/proto/broker/v1/broker.proto), [service schema](../../api/proto/broker/v1/service_control.proto), [filesystem schema](../../api/proto/broker/v1/filesystem.proto), [package schema](../../api/proto/broker/v1/packages.proto), [SDK transport and View](../../pkg/client/client.go), [service SDK](../../pkg/client/service_control.go), [runtime admission](../../internal/runtime/runtime.go), [runtime bounds](../../internal/runtime/limits.go), [native service ownership](../../internal/servicecontrol/service.go), [systemd submission](../../internal/servicecontrol/execute_linux.go), [pidfd actions](../../internal/platform/linuxprocess/action_linux.go), and [protocol framing](../../internal/protocol/frame.go), [session](../../internal/protocol/session.go), and [stream](../../internal/protocol/stream.go). No LSP interface was exposed for this planning assignment; these source interfaces were read directly.

The current service implementation reserves bounded submission/outcome evidence before mutation, admits four operations, and waits ten seconds by default or thirty seconds maximum. Closing it stops its private native waits; systemd retains already submitted jobs. The process path also has a four-action gate and retains its charge until the native action returns. Preserve these behaviors rather than replacing them with a universal disconnect-kills-job rule.

## 2. Identity, revisions, and evidence references

Use qualified typed references. Display names, paths, PIDs, package coordinates, source sequences, and authorization tokens are not interchangeable.

| Proposed reference | Required fields and checks | Lifetime and limitation |
| --- | --- | --- |
| `TargetBinding` | `registry_authority_id`, `enrolled_target_id`, `registry_revision`, SDK-authenticated transport identity, remote account/principal, native `host_id`, observed `boot_id`, namespace/security context, Broker `instance_id`. | Keep SSH host-key/certificate trust, cloud resource identity, and native machine identity separate. Cloned machine IDs and hostnames are not enrollment authority. |
| `BrokerAuthorityContext` | Trusted launch-policy identity, `policy_epoch`, policy digest, approval-verifier audience if configured, native effective principal. | Stdio does not automatically tell Broker the SSH host key or authenticated end-user identity. Client-supplied actor and enrollment labels are assertions unless a trusted binding attests them. |
| Existing `ProcessRef` | `host_id`, `boot_id`, `namespace`, `pid`, native `start_token`; held pidfd and native lifetime revalidation for action. | No process control from an observed service PID, socket owner PID, parent PID, or trace numeric PID alone. |
| `ServiceTargetRef` | Manager, exact scope/principal, canonical unit/name, Broker instance where applicable, manager connection/bus lifetime, native owner generation; optional invocation precondition. | Existing `ServiceControlRef` binds manager lifetime, not unit state. A service identity persists across invocations; native job and invocation references are separate. |
| `PackageTargetRef` | Host, provider and provider instance/database scope, native installation key, architecture when available, raw installed version/state, observation revision; catalogue/solver/source revisions separately. | Existing `provider_revision` is weak observation evidence. It is not an installation transaction, content digest, lock, or native conditional write. Preserve provider-native version semantics. |
| Existing root plus `FileTargetRef` | `FilesystemRootRef{id,generation}`, native encoding and exact relative components, held parent/object evidence, root policy epoch, native object identity, typed metadata/content preconditions. | New Broker/root generation requires fresh resolution and authority. Metadata revision and content hash do not create atomic CAS. Paths do not prove package ownership or immutable bytes. |
| `ProviderObjectRef` | Provider connection identity, scope/tenant, object UID/UUID/native handle and generation, host/boot/namespace association where proven. | Container names, cgroup text, VM process names, ifindex, and storage labels cannot substitute for native lifetime evidence. |
| `OperationRef` | `owner_kind`, `owner_id`, `owner_epoch`, operation ID, target binding, contract version. | Broker-local IDs expire with their Broker. Provider IDs follow the provider's actual persistence and retention contract, not the transport's lifetime. |
| `EvidenceRef` | Source identity, canonical query digest, Broker instance/source generation and sequence or native cursor; record ID, field path, observation interval; optional archive record ordinal/digest. | A cursor names evidence, not authority. Replayed evidence never grants a live target reference. |
| `RevisionCondition` | Typed subject, expected identity/value/revision, source and freshness, comparison rule/version, enforcement strength, required failure behavior. | Distinguish `NATIVE_CONDITIONAL`, `EXCLUSIVE_OWNER`, `COOPERATING_WRITERS`, and `READ_COMPARE_RACY`. Reject a stronger required guarantee instead of silently downgrading. |

Do not copy this common table into a new cross-domain identity parser. Domain adapters validate their native references. The coordinator validates the enclosing target, policy epoch, and digest bindings, then delegates native checks.

## 3. Proposed contract objects

The following shapes specify fields and semantics, not protobuf field numbers or exported methods. Use generated typed domain messages and compiled-in adapters. Do not add `map<string, any>`, arbitrary method/property calls, a command string, or a generic argv payload to the operation domain.

### 3.1 Intent and immutable plan

`OperationIntent` contains:

- `contract_version`, client `attempt_id`, correlation/incident reference, actor assertion with its authentication source, and `TargetBinding`.
- One typed domain intent: process signal, service action, package provider transaction, rooted filesystem action, resource setting, resolver/network action, certificate binding, or a specifically negotiated provider verb. An unknown variant fails before native work.
- Exact direct targets and parameters, source-qualified precondition evidence, requested safety guarantees, finite budgets, and separately scoped opaque secret references.
- Required verification specification and compensation policy. A requested compensation is not permission to perform it automatically.

`OperationPlan` contains:

| Field group | Concrete proposed fields |
| --- | --- |
| Identity | `plan_id`, `plan_generation`, `contract_version`, `domain_contract_version`, target binding, typed intent, `plan_digest`, digest algorithm/version. |
| Provenance | Provider/backend identity and version, capability revision, policy epoch/digest, evidence references, native planner/validator version, collection window, missing prerequisite evidence. |
| Validity | Created/expiry clocks, maximum age, boot/manager/provider/root binding, preconditions and enforcement strength, material-change invalidation rules. |
| Preview | `preview_kind = NATIVE_DRY_RUN | PROVIDER_SOLUTION | READ_ESTIMATE | UNAVAILABLE`; direct changes, known dependent effects, impact completeness, scripts/hooks, network/download/cache effects, service interruption, reboot and data-migration risks. |
| Authority | Exact required grants, native rights, approval requirement/audience, sensitivity classes, required durability/recovery owner, lock classes and fencing requirement. |
| Work | Effective time/byte/record/native-call/handle/worker/staging/network budgets; queue and lock-wait limits; operation-specific critical phases. |
| Safety | Irreversible boundary, allowed native-cancel phases, disconnect behavior, input challenges, partial-effect model, unsupported guarantees, verification and conditional compensation specifications. |
| Outcome | `READY | INCOMPLETE | CONFLICT | UNSUPPORTED | NOT_APPLICABLE`; bounded typed reasons. Expiry and invalidation subsequently prevent admission/start. |

A native dry-run can itself cost CPU, read sensitive configuration, or contact a provider. Planning authority covers those effects explicitly. Repository refresh, secret retrieval, tracing activation, hardware wakeup, validation-tool launch, and network tests are never hidden inside a supposedly passive plan.

Compute `plan_digest` with a versioned, domain-separated SHA-256 canonical encoding. Specify ordered typed fields, exact native bytes, integer units, sorted identity sets, and presence; reject unknown mutation fields. Do not equate ordinary deterministic protobuf marshaling with a universal cross-language canonical format. Include referenced domain-plan artifact digests, secret reference/version/recipient, budgets, target, preconditions, impact unknowns, and compensation scope. Do not hash secret values or low-entropy passwords into approvals.

A large provider solution can be an immutable bounded plan artifact with paged inspection. Its digest and complete manifest enter the approved plan. Never approve a truncated list as the complete resource set. If the native manager can cause dependency effects beyond enumerable targets, declare that uncertainty and its authority/risk boundary. Reject callers requiring a provably bounded closure when the adapter cannot supply one. An exact systemd unit grant still does not sandbox that unit's dependency effects.

### 3.2 Approval and authority remain separate

`ApprovalBinding` contains `issuer`, `key_id`, verifier/audience, authenticated approver, decision ID, exact plan digest and contract version, authenticated target binding, approved direct/affected resource scope, evidence/precondition digest, policy constraints, secret references, permitted compensation, issued/not-before/expiry times, nonce, and allowed use count. A signature or trusted local approval channel must establish its origin. `approved: true`, agent reasoning, a log message, and an SSH login do not.

The application owns approval collection and durable approval history. Broker verifies an approval only when explicitly configured with trusted verifier keys/channel and a trustworthy target audience mapping. No public key or approval URL comes from the untrusted request. Without that deployment, report `APPLICATION_ENFORCED_ONLY`; do not claim Broker-enforced approval. A plan requiring host-verifiable approval is unavailable until this binding exists.

`AuthorityDecision` records capability support, policy permit/deny and epoch, exact resource/action grant, native privilege result or `NOT_YET_CHECKED`, approval verification state, and safe reason codes. `AuthorityCheck` is read-only explanation, not a grant-minting RPC. Repeat required policy, approval, and native checks at start. A valid approval cannot override a denied grant or native permission failure.

### 3.3 Attempt, receipt, and verification

`OperationAttempt` records immutable intent/plan/approval digests, actor provenance, attempt and operation IDs, target, admission reservation, actual owner/durability contract, lock/fence references, effective budgets, and separately evolving state facets.

`OperationReceipt` records:

- Receipt owner/epoch, receipt revision, event sequence, contract version, target and attempt identity, plan/approval/policy digests, actor authentication provenance, and parent orchestration reference.
- Admission decision; revalidation results; lock/fence acquisition and release evidence; submission start/return clocks; native operation identity and raw native status when safe.
- Native completion, observed effects, per-object partial effects, achieved publication/durability, observation termination reason, cancellation requests/results, and audit-write/cleanup status separately.
- Fresh verification references, remaining unknowns, required recovery owner, and separately approved compensation references.
- `retention_class`, `status_recovery_scope`, retention deadline if promised, provider retention uncertainty, and explicit `receipt_complete` versus omitted enrichment.

A receipt is an assertion by its stated owner, not universal OS audit or proof against a privileged/same-account attacker. A hash chain detects some archive changes only relative to a trusted retained head. Durable signing/retention belongs to a configured external/provider owner.

`VerificationSpec` contains source-qualified predicates, target lifetime, freshness/skew and window limits, baseline reference, allowed network probe scope, stable evaluation rule/version, required/optional checks, success/failure thresholds, and maximum work. `VerificationResult` is `NOT_RUN | RUNNING | PASSED | FAILED | INCONCLUSIVE | UNSUPPORTED`, with cited observations and gaps. Native success never automatically sets verification to passed. Fleet application semantics and control-cohort decisions remain application-owned.

## 4. Lifecycle: separate each decision and boundary

### 4.1 Proposed surfaces and ordering

1. **Describe capability.** Return provider/scope/version, supported intent variants, authority requirements, precondition strength, budgets, cancellation, durability, and recovery limitations. Capability discovery grants nothing.
2. **Inspect evidence.** Obtain fresh typed references and prerequisite observations. An investigation hypothesis remains application state, not a native precondition.
3. **Plan.** Produce and retain an immutable bounded domain plan or an explicit incomplete/unsupported result. Do not hold native mutation locks while a person reviews it.
4. **Approve.** Application obtains the bound approval through its own trusted interaction/service. Agent-generated text cannot approve itself.
5. **Check authority and admit.** `OperationAdmit(plan_ref, attempt_id, approval_binding)` validates immutable bindings and policy, reserves attempt/receipt/native-work capacity, and returns a short-lived `AdmissionRef`. It performs no target mutation and starts no installer. Admission does not promise later native permission or unchanged state.
6. **Start once.** `OperationStart(admission_ref, plan_digest, attempt_id)` has no replacement parameters. Recheck policy/approval/expiry, identify required resource locks, acquire native locks within the bounded wait, and revalidate under those locks immediately before submission. If provider planning requires its lock, perform its final solve/revalidation there; a changed solution invalidates the plan rather than widening approval.
7. **Cross submission boundary.** Record submission intent before the native mutating call. Distinguish the call entering, authoritative rejection, returned native operation identity, and a lost/ambiguous response. A successful application-level Start acknowledgement alone does not prove native completion.
8. **Observe progress.** `OperationInspect` and `OperationWatch` return source-qualified typed progress and receipts. Native owner continues according to its declared contract when a watcher closes. Progress is never telemetry snapshot membership.
9. **Cancel explicitly.** Request cancellation stops waiting/observation. `OperationCancelNative` requires its own authorization and exact operation/phase; it reports accepted, denied, unsupported, too late, raced with completion, or unknown. Neither request is rollback.
10. **Reconcile.** `OperationReconcile` queries the authoritative owner and fresh native evidence, under read authority. It never resubmits the mutation. Preserve undecidable submission/completion after an expired native job or lost ledger.
11. **Verify and compensate.** Run fresh checks. A conditional restore/compensation is a new typed plan, approval, authority check, and attempt linked to the first. Never erase the first attempt's failure or unknown result.
12. **Release and retain.** Release only owned reservations, handles, and locks. Append receipt/audit events under the advertised retention policy. Do not clean up independently owned services or native transactions.

Native lock acquisition and revalidation ordering is provider-specific: acquire the lock that protects a relevant condition before validating that condition. The common sequence must not imply that an unlocked read followed by a lock is a native CAS. SDK never retries an admission/start merely because the transport returned an error.

### 4.2 State facets, not one misleading job status

| Facet | Proposed values and meaning |
| --- | --- |
| Admission | `REJECTED`, `RESERVED`, `EXPIRED`, `RELEASED`, `STARTED`. Only `RESERVED` permits one start within its scope/TTL. |
| Execution phase | `REVALIDATING`, `WAITING_NATIVE_LOCK`, `PREPARED`, `SUBMITTING`, `NATIVE_QUEUED`, `RUNNING`, `WAITING_INPUT`, `APPLYING`, `FINALIZING`, `RECONCILING`. Publish only phases actually known from the provider. |
| Submission | `NOT_ATTEMPTED`, `IN_PROGRESS`, `NOT_SUBMITTED`, `SUBMITTED`, `INDETERMINATE`. `IN_PROGRESS` and `INDETERMINATE` may already have effects. |
| Native completion | `NOT_OBSERVED`, `RUNNING`, `SUCCEEDED`, `FAILED`, `CANCELED`, `TIMED_OUT`, `UNKNOWN`. A wait deadline does not become native `TIMED_OUT`. |
| Effects | `NONE_PROVEN`, `EXPECTED_EFFECTS_OBSERVED`, `PARTIAL_EFFECTS_OBSERVED`, `CHANGED_UNCLASSIFIED`, `UNKNOWN`; per-resource effects and unknown coverage remain available. |
| Persistence | `NOT_REQUESTED`, `ACHIEVED`, `NOT_ACHIEVED`, `PARTIAL`, `UNKNOWN`, with provider-specific scope. Atomic visibility and crash durability are separate. |
| Observation | `ATTACHED`, `DETACHED`, `ENDED`, `LOST`; include cause and last known event sequence. Ending observation does not make native work terminal. |
| Cancellation | `NOT_REQUESTED`, `WAIT_ONLY`, `NATIVE_REQUEST_ACCEPTED`, `NATIVE_REQUEST_REJECTED`, `TOO_LATE`, `COMPLETION_RACE`, `UNKNOWN`; final cancellation requires native terminal evidence. |
| Verification | The independent values in §3.3. |

Pre-submit denial, stale identity, expired approval, or exhausted capacity can prove `NOT_SUBMITTED` only if the mutating call did not run. An authoritative native rejection may also prove it according to that provider's documented semantics. Generic transport/close/decode errors cannot.

Terminal native evidence is append-only knowledge. Late reconciliation may resolve an unknown result; it cannot silently overwrite a known native failure because the service now looks healthy. Preserve contradictions and corrective evidence as new receipt revisions. End a watch with its observation status even when the native outcome remains unknown.

### 4.3 Input challenges

A provider can report a typed `InputChallenge` only when it exposes a safe pausable phase: challenge ID/nonce, provider phase, finite choices, impact, expiry, and required authority. No free-form stdin, password prompt answering, or prompt-text matching belongs here. Default admission requires a noninteractive solution. If a new choice changes approved effects, pause only when the provider can safely do so, then require a new plan/approval or use supported native cancellation. If safe pausing is unavailable, report the actual native failure/uncertainty. Do not hang an installer behind an abandoned UI prompt.

## 5. Locks, leases, fencing, replay, and durability

### 5.1 Ownership rules

Use a deterministic ordering of qualified resource lock keys. Keep Broker-local overlap locks distinct from provider locks and fleet leases. A local mutex coordinates only that Broker's attempts. It does not coordinate two SSH-launched Brokers, native administrative tools, or another manager.

Respect provider locking and report lock owner/visibility/wait state when safely available. Never delete lockfiles, steal another transaction, or kill its process to satisfy a wait budget. A package database lock can protect package writes without protecting arbitrary maintainer-script effects or every configuration file.

A proposed `LeaseBinding` includes authoritative issuer/store identity, target/resource scope, owner, lease ID, generation, expiry semantics, and monotonic fence. The orchestrator renews and durably records fleet leases. A target must enforce fencing on every relevant new write, or the advertised capability is only cooperative coordination. An ephemeral Broker cannot promise global fencing from an SDK token.

For a transient Broker, strong fencing requires a native provider conditional version or an approved durable target authority that remembers the greatest accepted fence across Broker processes/restarts. Otherwise reject `require_target_fencing`. Do not create a hidden local database to make this claim true. A native transaction already applying may continue after lease expiry; fence new work and reconcile existing ownership before a successor applies. Never terminate an installer critical section solely because a controller lease expired.

Check approval/lease UTC validity using a configured trustworthy time basis with uncertainty and a local monotonic maximum-use interval. Unsynchronized/stepped time must not extend approval lifetime. If the required validity cannot be established, refuse before submit. Monotonic deadlines are scoped to one boot; they are not cross-host lease timestamps.

### 5.2 Idempotency and replay scopes

| Request or event | Scope and rule |
| --- | --- |
| Passive read retry | Caller may explicitly retry within its original authority/budget. New observations retain new intervals and possibly new generations; do not imply an atomic repeat. Active diagnostics/refreshes can have cost or effects and need their own retry policy. |
| Admission deduplication | Key is authenticated principal + target + owner epoch + domain + client attempt ID. Same key/digest returns the same reserved/expired/started attempt while retained. A different digest is a conflict. This never starts work. |
| Start deduplication | An authoritative owner can suppress a duplicate only within its advertised ledger scope and retention. Repeated Start returns the same receipt/status without another native call. The SDK does not automatically invoke this after an ambiguous transport error. |
| Broker-local receipt | Re-query only the same instance/owner epoch. A restarted Broker returns `OWNER_EPOCH_GONE`/unavailable, not `NOT_FOUND` interpreted as never submitted. |
| Provider durable idempotency | Advertise only if the provider/approved owner stores and enforces the key. Bind target, plan, principal, fence, and relevant provider epoch. State whether retention crosses service restart, host reboot, and provider upgrade. |
| Observation replay | Match operation owner/epoch, contract, visibility policy, and event cursor. An expired progress suffix produces a gap plus current receipt, not replayed native work. |
| Business idempotency | Backup, payment/import timer, migration, cloud acknowledgement, password hook, restart, and package script semantics remain with the actual business/native owner. Common receipt deduplication does not make these effects exactly-once. |

Retain unexpired deduplication records/tombstones rather than silently evicting and accepting the key anew. Reject further admission when reserved capacity cannot honor the advertised replay window. After the window, return `REPLAY_WINDOW_EXPIRED`; a new attempt requires a new decision. An external caller must retain the first attempt as unresolved when appropriate.

Writing an intent ledger, calling a native API, then writing a receipt are usually not one transaction. A crash between those steps can leave submission indeterminate even with fsynced intent. Claim exactly-once native effects only for a provider that atomically enforces the submitted identity or offers conclusive reconciliation. Otherwise advertise at-most-one native submit attempt per retained owner record, with an explicit crash ambiguity window. Never rerun an unknown intent on owner recovery merely because the ledger lacks completion.

### 5.3 Durability is a matrix, not a boolean

Every capability and admitted attempt returns `DurabilityContract`: owner kind/reference, continuation after client loss, Broker exit, owner restart, and host reboot; status-recovery mechanism; receipt/audit retention; output retention; and recovery responsibility. Values can be `CONTINUES`, `STOPS_OBSERVATION`, `BEST_EFFORT`, `UNSUPPORTED`, or `UNKNOWN`, qualified by native evidence.

| Work | Owner and continuing effects | Honest boundary |
| --- | --- | --- |
| Read/watch/trace | Broker owns only admitted collector work and its own instrumentation. | Stop observation and owned hooks; retain blocked-work charges until completion. No historic recovery after Broker exit. |
| Existing process signal | Kernel/qualified target process owns accepted signal effects. | No persistent native job/receipt and no recall. A cleanup error can follow successful signal submission. Fresh disappearance evidence cannot restore lost process state. |
| Existing systemd action | systemd owns submitted job/unit. | Job may continue when Broker disappears, but job result retention is transient. A new Broker cannot recover a vanished JobRemoved result from current active state alone. |
| Future package transaction through a native service | Native service owns transaction only if its actual API/lifetime proves that behavior. | Query provider ID and database/history; service restart/reboot guarantees vary. Broker disconnect only detaches observation. |
| Package CLI run by transient Broker | No accepted durable owner today. | Do not advertise safe applying transactions. Parent lifetime tricks, detached processes, an SSH shell, or merely ignoring cancellation do not establish recovery ownership. Require approved durable provider/runner deployment or report unsupported. |
| Future rooted file commit | Filesystem provider owns staging/publication; a durable owner is needed only for promised post-Broker recovery. | Cleanup uncommitted staging when safely owned. Commit may have occurred before receipt or sync error. Report publication and achieved durability separately; no universal strong CAS. |
| Management-path network change / freeze | Native checkpoint manager or explicitly approved durable recovery owner must be armed before effects. | A client timer/heartbeat is insufficient. Require independent recovery and conditional restore, or refuse the safety claim. Never freeze the recovery/management owner. |
| Runtime/hypervisor/cluster/cloud action | Actual provider/controller owns continuing effects. | Native completion, guest/workload readiness, and retained operation identity vary. Cloud acknowledgement can be irreversible. |
| Future arbitrary execution | External application SSH tool or separately reviewed execution supervisor. | Its disconnect/cancel policy is separate from typed package/provider work. No universal kill-on-disconnect hook applies across these classes. |

Long work does not need an open watch. Reattach observation to the provider by receipt when possible. SDK closure, watch deadlines, UI navigation, and Broker shutdown must never silently kill all applying package work. If a provider cannot support safe continued work or bounded recovery, the mutation capability stays unavailable; observation can still ship.

Audit durability is independent. If policy requires a durable pre-submit audit, admission must confirm a configured sink and reserve its write. Sink failure before submit fails closed. Sink failure after effects becomes `audit_incomplete` with preserved outcome/uncertainty, not a fabricated “operation failed without change.” Neither an external audit sink nor an application receipt can eliminate a lost native-submit response by itself.

## 6. Per-operation safety contracts

All rows require exact target, independent authority/native rights, plan/approval policy, bounded admission, native revalidation, truthful submission/partial-effect receipt, and separate verification. The table adds non-interchangeable domain requirements. Future rows specify adapter gates, not authorization or delivery commitments.

| Operation family / status | Preconditions, privilege, and lock scope | Cancellation, uncertainty, and verification |
| --- | --- | --- |
| Linux process signal / current | Full existing ProcessRef; process-control grant; native signal permission; held pidfd and lifetime checks. SIGTERM and SIGKILL remain distinct approvals. | Before submit can prove no signal; after acceptance cannot recall it. Preserve send-versus-close error ambiguity. Verify old lifetime, not a reused PID. No resurrection or automatic escalation. |
| Linux loaded service action / current | Existing exact manager/scope/unit/action grants and native manage-units rights; fresh reference; manager/bus revalidation. Preserve native `fail` job mode and no implicit activation/elevation. Known dependency impact is not a unit-state CAS. | Existing cancellation stops waiting, not CancelJob. Preserve native job result even if after-state differs. Verify invocation/listener/application separately; never substitute restart for reload or retry unknown restart. |
| Windows service action / future | Exact SCM service/manager identity; minimal native access handles; accepted controls, state, dependency/shared-process impact and checkpoints. | SCM pending and native terminal states remain separate. No shared-process kill, all-access fallback, recovery-policy edit, or `sc`/PowerShell fallback. Verify native transition and application readiness. |
| Darwin launchd control / unavailable generally | Current public observer remains partial/read-only. No public arbitrary launchd control is inferred. SMAppService applies only to owning app helpers on supported macOS. | Separately approved external tool execution may be offered outside Broker. Do not claim generic launchd cancellation, stable bootstrap-domain coverage, or private XPC support. |
| Runtime CPU/memory/I/O setting / future | Exact owned manager/group/device identity, previous values, effective ancestor limits, native write rights and controller support. One owning manager must serialize the setting. | Native cancellation may be unavailable after write. Lowering memory can trigger irreversible OOM; restoring a setting cannot undo missed work. Conditional restore requires the exact value still owned by this attempt. Verify resource and app windows. |
| Owned freeze/thaw / future | Exact owned group, qualified members/dependencies, native permissions, management/recovery exclusion, durable thaw ownership. | Accepted write is not observed frozen completion. Transport loss cannot strand the recovery promise in SDK memory. Thaw only an owned freeze; refuse absent recovery contract. |
| Package transaction / future | Provider-native solution and version rules; database/repository/solver revisions; scripts/hooks, removals, download/trust/reboot/migration evidence; exact package grant; native service rights/locks and approved durable owner. | Provider phase-specific cancellation only. Never kill a database critical section on disconnect, steal locks, refresh repositories implicitly, or retry unknown apply. Reconcile provider/database/payload evidence, then application health. Downgrade is not generic undo. |
| Rooted config replacement / future | Exact existing root/native names, object/content preconditions, independently granted bytes/write/metadata scope, bounded private staging, validator authority, tested publication/concurrency guarantee. | Abort unpublished owned staging if possible. Rename/publication, sync, and close have separate outcomes. No hash-then-rename CAS fiction, truncate fallback, or automatic reload. Verify published and loaded revisions; restore only under a valid conditional ownership check. |
| Mode/owner/ACL/label repair / future | Held object identity, minimal typed delta, previous metadata, service credential and inherited/MAC semantics, exact native rights. | No recursive global relaxation or privilege enabling. Re-read exact applied metadata and authorized service access. Restore only unchanged applied state; DAC simulation is not proof of every effective access check. |
| Certificate binding / future | Public chain/name/expiry/trust evidence, opaque exact key/secret version reference, consumer set, old usable binding, explicit store/file/reload grants and network retrieval policy. | Never publish private key bytes. Activation, consumer reload, endpoint fingerprint, and app authentication are separate effects. Revocation/compromise is not reversible; old revoked material cannot be a rollback target. |
| Resolver setting/cache action / future | Authoritative manager, exact link/provider generation, previous effective/persistent policy, explicit network privacy scope. Cache flush is its own mutation. | No blind generated-file replacement or public-DNS fallback. Conditional restore must not overwrite DHCP/VPN changes. Verify same source/name/type and app behavior, not only configuration row. |
| Route/firewall/profile apply / future high risk | Exact owner/table/rule/profile/native generation, management-path analysis, native rights/locks/transaction, approved checkpoint scope and independent access/recovery. | Arm native/durable recovery before change. Local atomic acceptance does not prove reachability or persistence. Lost transport leaves unknown; independent proof controls commit. No broad flush, lock theft, or assumed whole-host checkpoint. |
| Active DNS/TCP/TLS/health/trace/health-refresh / future diagnostics | Exact destination/name/interface/device/provider, network/instrumentation grants, retrieval policy, duration/byte/concurrency bounds and native activation ownership. | Stop only owned instrumentation; report loss/uncancellable work. A “read” may contact remote services or wake hardware. No endpoint expansion, scanning, silent retry, or hidden trace activation. Host collectors belong to diagnostics/provider plans. |
| Selected file quarantine/delete / future | Exact unchanged regular-file identities under explicit root/delete grants, retention/backup policy, allocation evidence, bounded object set. | Deletion and partial recovery are explicit effects. No arbitrary FD truncation or blanket log vacuum. Verify actual allocation/write-path recovery. No undo without a retained usable object. |
| Container lifecycle / future provider | Exact daemon/container lifetime, standalone ownership versus controller, grace and persistent-volume impact, native provider rights. | Native action can outlive watcher. Reconcile runtime state/events with gaps; verify sustained readiness. No exec/prune/remove/image pull or daemon-process kill as fallback. |
| VM graceful lifecycle / future provider | Exact connection/domain UUID, state reason, guest-agent support, storage/dependency/backup and owner checks. | Provider transition is not guest/application readiness. Graceful shutdown/reboot is distinct from force destroy, guest exec, or snapshot restore. Reconnect boot/generation changes invalidate baselines. |
| Pod eviction/cloud acknowledgement / orchestrator-owned | Exact provider target UID/event/resources, RBAC, disruption/quorum/failure-domain capacity, drain and fence evidence. | Respect provider denial; no force delete/auto-ack. Request cancellation may not stop controller work. Verify replacement readiness; acknowledgement can let maintenance begin and has no generic rollback. |
| Scheduled typed action / external durable owner | Versioned definition/owner, timezone, exact intent template, bounded targets, approval validity at run time, misfire and overlap policies, native owner durability. | A schedule is not its run. Cancel future runs separately from applying runs. Never catch up missed business work automatically or treat an observed cron script as an approved typed operation. |
| Backup/restore/storage/power changes / provider-owned future gates | Provider identity, exact resources, holders/mounts/root/boot/HA use, backup/restore consistency, native transaction and irreversible approval. | No automatic repair/format/reshape/reboot merely to diagnose. PID or archive completion is not restore correctness. Provider plan must specify partial effects and recovery; this lifecycle supplies no missing storage algorithm. |

## 7. Native isolation, finite admission, and wire evolution

### 7.1 Preserve actual current bounds

Do not relax v1 flow control to make jobs appear reliable. Current framing limits are 1 MiB default frame length, 8 MiB hard frame length, six-byte header within that length, eight outstanding payload frames per stream, eight outbound/inbox frame slots, 8 MiB connection pending bytes with 64 KiB control reserve, and at most 32 streams. The receiver reserves each operation's full negotiated response window before opening it. Byte credit and frame-count credit both apply; control traffic must remain live.

Current runtime bounds include four collection workers, four process-action workers, 512 KiB encoded batches, 8 MiB native snapshots, 65,536 records, 128-record snapshot chunks, 256 default LIST records, and 4,096 maximum page records. Default group/subscription limits are 16/32 with hard caps 128/256; default retained snapshot budget is 32 MiB. New evidence or job machinery must respect these limits rather than multiplying a hidden pool behind each request.

### 7.2 Proposed initial policy limits

These are implementation starting limits, not measurements or overrides of existing domain/wire caps. Compute effective limits as the minimum of request, grant, server, native-provider, and negotiated wire constraints. Return them during planning/admission.

| Resource | Proposed initial limit and owner |
| --- | --- |
| Plans | Broker retains at most 16 live plan cores, 64 KiB each, 1 MiB aggregate. Default validity 60 seconds; maximum five minutes when domain evidence permits. Larger immutable provider artifacts need separate approved ownership, at most 8 MiB total and 64 KiB pages initially. |
| Reservations/attempt records | At most four new active lifecycle attempts, also passing existing domain-native gates. Admission TTL ten seconds, maximum thirty seconds. No unbounded coordinator queue; native queueing is explicitly reported. |
| Volatile receipts/deduplication | At most 64 records and 1 MiB aggregate, including active reserved receipt cores. Reserve at most 16 KiB core per attempt before effects. Terminal retention five minutes within the same instance; reject admission rather than evict unexpired promised records. This retention is not durability. |
| Progress | At most 128 events or 256 KiB per active attempt, whichever comes first; at most eight events and 64 KiB per page. Keep latest receipt separately. Overflow emits a qualified progress-gap boundary and requires status reconciliation; it never silently discards events or kills native provider work. |
| Native waits | Initial lock/submit observation wait ceiling thirty seconds, shorter caller deadlines allowed. Long native work is provider-owned and separately observed; a watch/inspect deadline is not its execution deadline. |
| Evidence bundle | At most eight named sources, 8 MiB aggregate returned evidence, and two concurrent source requests per bundle, sharing existing global/native gates. Required freshness/skew must be achieved or reported unsatisfied. No automatic retries to chase an impossible skew bound. |
| Evidence query | At most eight source selections, 32 typed predicates, three bounded equijoins, relation expansion depth two, 65,536 scanned loaded rows per source, 131,072 emitted relations, and top-k at most 1,024. Source-native work has independent calls/entries/bytes/deadline caps. |
| Query pages and caches | Default 256 rows; maximum 1,024 or 256 KiB encoded page, whichever binds. SDK evidence/index budget 64 MiB default across sources, relations, pending snapshots, and pinned generations; caller may lower it. No silent eviction of a required proof. |
| Text and references | Bounded enum/raw-code fields; default 1 KiB safe explanatory text and 256-byte opaque operation IDs. Larger native names/path components use existing domain encodings/limits, not display-text truncation. Fail an unrepresentable required target before effects. |
| Native work isolation | One charged worker per admitted blocking call; at most the admitted domain worker count. No goroutine/process per progress event, row, or retry. Separate handle, staging/disk, network, and output charges remain domain-owned. |

A bound on returned rows does not bound a collector's scan. Return admitted and actual work counters plus `capped`/`deadline` coverage. Plan artifact pages and progress pages fit negotiated frames including envelopes; none can borrow telemetry history as an unbounded spool.

### 7.3 Worker and executor ownership

Use cancellable native APIs and handle closure when supported. Some syscalls, FUSE/remote filesystems, native libraries, and provider IPC can remain blocked. Cancellation may return control while work still occupies a worker/handle budget. Keep that charge until actual completion/reaping; expose blocked work and deny new admission when exhausted. Do not create replacement goroutines to simulate a timeout.

Finite resource accounting is enforceable even when a universal finite kernel-call completion time is not. Advertise this limitation. Reject a caller requiring a hard completion/cleanup deadline that the backend cannot enforce. A helper process stuck in kernel work is not free merely because a kill was requested.

Use a fixed, bounded provider-specific worker process only where crash isolation, unsafe native library state, or a documented tool backend makes it necessary. Its IPC accepts one reviewed typed domain request, has finite input/output/handle budgets, inherits no protocol descriptors or unrelated credentials, and reports worker death/submission ambiguity. This is not a dynamic plugin engine or generic executor. Native libraries that cannot be safely unloaded/reentered keep their own finite worker gate.

Keep provider-owned applying work out of a supervisor whose teardown kills its entire process group/job indiscriminately. For a future separately authorized diagnostic executor, finite deadline and owned-child cleanup may be appropriate; its policy must not be reused for package transactions. Do not run Broker as root or wrap arbitrary argv with sudo/doas/pkexec. Any required privileged helper is separately installed by an administrator, authenticates callers, enforces exact native resource/action policy, and exposes no generic command launch.

### 7.4 Schema and protocol cutover

Add dedicated typed operation-control request/result payloads, separately negotiated domain contract versions, and a dedicated operation discriminator. As with current service control, an old peer must reject the discriminator before ignored fields could become another action. Keep process `Action`, filesystem payloads, telemetry selectors, and capability remediation text unchanged in meaning.

Plan/admit/start/inspect/reconcile/cancel/release remain bounded unary requests. Define operation progress as a separately recognized server-streaming request with typed operation events outside telemetry `records` and HISTORY. Update both peers' operation range/cardinality checks and advertise the feature before SDK use; current v1 only recognizes WATCH/HISTORY as streaming. Existing frame types, response credit, and single client REQUEST per stream can remain v1 if this additive operation/cardinality negotiation is proven compatible. Do not change GET or EXECUTE into hidden streaming calls.

This plan needs no client DATA/upload channel or bidirectional generic execution. If later execution input streaming or new frame semantics are required, negotiate a new wire version. Arbitrary output, secret input, filesystem content, operation receipts, and telemetry history must never be conflated.

## 8. Structured evidence queries and relations

### 8.1 Source envelope and availability

`EvidenceSource` contains authenticated target context, native host/boot/namespace/security scope, Broker instance, descriptor/contract and backend/native version, source generation, canonical query digest, requested/effective selectors and fields, policy/sensitivity class, and capability revision. Record original collection start/end, native event time, Broker observation time, SDK ingestion time, and their clock domains separately.

`ClockEvidence` contains clock name/type, boot scope, tick frequency, actual resolution, suspend semantics, wall/monotonic calibration brackets, error bound if known, synchronization source/state, and detected step/reset. Preserve raw values. Monotonic clocks never compare across hosts or boots. Fleet ordering is a partial order of uncertain intervals, not a sort of falsely precise nanoseconds. Windows GetTickCount64 baseline is not QPC; an actual QPC timestamp needs frequency. Clock steps invalidate affected rates/windows without rewriting retained raw event time.

Each optional field has `availability = AVAILABLE | UNREQUESTED | DENIED | UNSUPPORTED | GONE | FAILED | CAPPED | REDACTED | STALE | UNKNOWN`, source, unit/scale, native raw enum/code where applicable, freshness, and evidence reference. A measured zero is present `AVAILABLE`. Empty dependencies, PID zero, missing log entries, unreadable package state, and missing capacity cannot be manufactured as healthy absence.

`Coverage` separates requested/effective scope, enumeration completeness, field completeness, native facility visibility, time window, polling/event mode, activation window, and known/unknown loss. An enumeration-complete record set does not imply every field was visible. An incomplete scan does not delete unseen previous members without a native targeted absence proof. A current baseline after loss does not recover missed short-lived events.

Use tagged cursor families: telemetry resume token; live LIST continuation; native log cursor/bookmark; operation-event cursor; archive position. Bind each to source/owner generation, query, visibility policy, and contract. Do not serialize them into one apparently interchangeable string API.

`EvidenceGap` contains source/window, last-known/next-known references, reason, count when known, and recovery choice. Reasons include native overrun/loss, polling blind interval, rotation/retention expiry, invalid cursor, source/owner/boot reset, permission change, query mismatch, transport loss, recording quota, and unknown end-of-window. Redaction is separate coverage, not a guessed event-loss count. Never substitute zero when a loss count is unknown.

### 8.2 Proposed SDK query contract

`EvidenceQueryPlan` is an SDK plan over explicit local source requests and already loaded or recorded evidence. It is not a Broker-wide arbitrary SQL engine. Inputs are:

- Named typed source selections, exact provider/namespace scope, projection, native selectors, evidence window, freshness and sensitivity.
- Required/optional sources, maximum skew, total bytes/work/deadline, pagination/capture policy, and explicit permissions for active queries or content.
- Whitelisted typed equality/range/set predicates; known-key equijoins; bounded time-window correlation; top-k with defined metric semantics and stable tie key; bounded relation expansion.

Return pushed-down predicates, loaded-row filters, expected/native scan work or `UNKNOWN_COST`, required grants, unavailable predicates, cardinality/budget estimates, effective limits, and required source revisions. Unsupported predicates fail or become explicitly omitted optional terms; never widen to an unfiltered query. No arbitrary SQL, script, regex execution, recursive glob, shell command, or automatic enrichment.

`EvidenceQueryResult` returns immutable pages, query revision/digest, source manifests, actual work, coverage matrix, unmet freshness/skew, typed partial errors, truncation reason, continuations, and transformation provenance. A “complete” bounded top-k over partial source coverage remains partial. Counts distinguish observed count, known total, and unknown total.

Initial execution stays SDK-side: coordinate existing calls and dedicated future domain reads, honor connection admission, and build hash indexes over qualified keys. Only domain-native filtering runs in Broker. A bundle does not request all probes, trigger tracing, resolve every owner, fetch all logs, or hash all files. Retained native journal/Event Log/PCP data can predate Broker only when that actual backend and authority exist. Broker's one-minute memory history cannot substitute for it.

### 8.3 Typed temporal relations

`EvidenceRelation` contains typed endpoints, relation kind, source scope, validity/observation interval, proof class, original evidence references, transformation algorithm/version and parameters, field coverage, and any ambiguity. Proof classes are `NATIVE_OBSERVED`, `LIFETIME_VALIDATED_DERIVATION`, `TEMPORAL_CORRELATION`, and `HYPOTHESIS`; confidence does not upgrade one class into another.

Prioritize these relations when source providers supply the required facts:

- Service identity → invocation → native job; invocation → qualified process/resource group → pressure/limits.
- Process lifetime → held executable/file object; package installation → provider file claim; file claim → separately verified current bytes; transaction → changed package/config → observed invocation.
- Socket lifetime → stable owner set and completeness; transport attempt → route/DNS/TLS query scope; chosen route is not proof of every firewall or remote path.
- File → mount namespace/volume → block-stack edges; preserve multiple paths and avoid double-counting partition/parent I/O.
- Pod UID/container ID/VM UUID → proven provider/native group; workload controller ownership stays external when host evidence cannot establish it.
- Operation → approved plan → native job → effects → verification; capture every unknown boundary rather than implying causality from timestamp proximity.

Do not join a numeric main PID or log `_PID` directly to whichever current process has that PID. Journal-added fields have stronger provenance than client MESSAGE, but stream inheritance can still make writer attribution ambiguous. A package receipt's claimed path does not prove the loaded executable or library. Resource names/path-looking strings can support hypotheses, not mutation authority.

## 9. SDK immutable reconstruction and incremental materialization

The measured hotspot is repeated complete-view protobuf cloning, not proof that native collectors or Console rendering are slow. [Local Darwin evidence](../evidence/local-darwin-performance.json) attributes 14,067,368 allocated bytes to `View.Snapshot`, including 13,871,744 beneath cloning, in a profiling run with substantial instrumentation overhead. The same-code synthetic 10,000-record full-update fixture used 55,013,033 bytes and 550,267 allocations per operation with eight-chunk drains and ten materializations. Those figures exclude native collection, real transport scheduling, Console rendering, and UI interaction. They are neither an old-source speedup nor a production target.

First retain today's correct behavior: drain `RecvBatch` in order, apply every batch, commit only a matching complete snapshot boundary, and materialize only at deliberate presentation/query boundaries. On GAP/RESET/mismatch expose unsynchronized state and an explicit resnapshot decision. Event-only streams remain event timelines, not fabricated complete views.

Then add a separate immutable SDK materializer:

1. One owner serializes source application. Copy each changed protobuf record at the public mutable boundary, or decode directly into a private immutable domain representation when an internal ownership path proves exclusive ownership. Never rely on a caller promise that an exported protobuf pointer stays unchanged.
2. Store immutable records with unexported fields, value getters, and copying byte/slice accessors. Expose no `ProtoReflect`, mutable protobuf pointer, or mutable internal map. An explicit protobuf export clones only requested records.
3. Maintain qualified-key indexes and reverse relation indexes incrementally. Update changed records/affected edges, not process × socket × service cross-products. Keep process forest/rate logic reusable in SDK; fold state, layouts, and focus remain frontend concerns.
4. Publish a bounded `MaterializationDelta` after each available drain: committed source token, changed immutable handles, removals, coverage/gap changes, and index revision. Initial snapshot builds pending state and publishes it atomically at the end. Never expose half a replacement snapshot.
5. Use immutable bounded map/index shards so a published generation copies only changed shards/entries. Do not add a general persistent-graph framework. Document shard size/copy cost and measure sparse versus full-update cases before choosing final constants.
6. Offer selected lookup, stable-key iteration, bounded sorted/top-k projection, and pinned immutable read generations. Build/sort only requested keys/columns; invalidate affected projections on delta. A full owned protobuf snapshot remains explicit and allocation-proportional to the requested full result.
7. Charge active/pending snapshots, changed records, indexes, projected rows, and pinned generations to the SDK budget. Start with at most two externally pinned generations and explicit release; reject further pins rather than mutate old data or retain unlimited history. A consumer holds immutable values it already owns, not an unbounded hidden SDK generation lease.
8. If a downstream materialization consumer lags beyond its bounded delta suffix, mark that projection invalid and rebuild from the latest committed immutable source under budget. Do not lose source events in transport or pretend an incident timeline remained continuous. Application recorders have their own exact ordered capture path.

Keep existing `View` ownership/API semantics until its callers move to the new materializer deliberately. A clean caller migration removes obsolete duplicate materialization/forest/rate paths; it does not expose unsafe shared pointers as a compatibility shortcut. Never make transport wait for rendering. SDK caches key by target/boot/source/query/policy/field scope; generation, policy, gap, and native identity changes invalidate affected entries/edges. Historical evidence remains immutable and marked stale rather than relabeled fresh.

## 10. Recording, fleet support, credentials, and execution boundaries

### 10.1 Durable evidence outside Broker

`EvidenceCaptureSpec` is application-owned: named query preset, exact sources/fields/targets, finite duration/bytes, sensitivity and redaction policy, retention/encryption, allowed recipients, and missing-history policy. Initial SDK preset defaults can be sixty seconds and 32 MiB, with an explicit five-minute capture ceiling before a new decision. These do not extend any individual Broker request/native limit. Capture is disabled until the application chooses a destination and retention policy.

Use a versioned archive manifest and length-delimited typed envelopes, with original source clocks/cursors, query/transform versions, record digests, gap/reset boundaries, redaction policy/version, and ordered archive positions. Store references rather than repeated entire bundles. Bound record length, total decoded bytes, nesting, indexes, and imported relations; start without implicit compression or external-reference retrieval. Import is offline and never connects, executes, repairs, or converts archived refs into live authority.

Reserve writer capacity before recording, and report quota/write/crash/truncated-tail gaps. Durable flush and retention guarantees belong to the chosen application store. If a recorder cannot keep up, end/mark its capture explicitly; do not backpressure live control indefinitely or silently discard evidence. Raw content, logs, arguments, filenames, hashes, and before-images can contain secrets. Retention of originals is separate from permission to view them. Archive hashes are not proof of native truth or automatic tamper-proof audit.

### 10.2 Fleet contracts are external

An orchestrator's `FleetPlan` freezes enrollment authority/registry revision, exact target set, per-target authenticated binding, expected boot/capabilities, per-target plan digests, rollout/cohort/failure-domain constraints, and bounded concurrency. Expanding a group after approval requires a new plan. Results arrive as ready, not in target-list order. Aggregate counts preserve succeeded, failed, skipped, canceled-before-submit, applying, and unknown children separately.

An external `ScheduleDefinition` is distinct from `ScheduledRun`: owner/definition revision, timezone/expression, missed-run policy, overlap limit, intent template, approval renewal policy, target-set resolution policy, and next-run explanation. Each run gets fresh plan/revalidation and per-target attempts. Default to no catch-up and no overlapping mutation of the same resource; any queue has a finite external limit. Installing a durable host schedule requires a separately accepted native schedule owner. Transient Broker does not run unattended schedules after disconnect.

Fleet leases/fences, maintenance/HA ownership, PDB/quorum, cloud drain acknowledgement, and canary gates stay with actual providers/orchestrator. An unreachable agent is not a stopped service or a fenced host. A monitor records execution target separately from probed endpoint/resource; an external TCP check cannot be attributed to the failed host's network namespace. Reconnect establishes a new Broker lifetime unless real continuity is proven. Do not cause reconnect storms, bulk reboot, or conflicting failover from missing telemetry.

SDK supplies source-qualified comparison/export/query primitives, not a durable fleet incident database or deployment ledger. Cohort matches and causal hypotheses cite retained observations and gaps. Central advisory retention/matching and secret rotation remain outside transient Broker.

### 10.3 Secret and prompt-injection boundaries

Use opaque provider-scoped secret references with tenant, version, purpose, intended recipient, and expiry/presence metadata. Never collect environment, export private keys/keychains, query cloud credential metadata paths, forward an SSH agent, or inherit local/Broker credentials by default. Secret input, if a future typed provider genuinely requires it, uses a separately approved private delivery channel. Do not put values in argv, URLs, plans, events, receipts, logs, traces, panic output, or ordinary history.

Approval binds secret reference/version/recipient, not secret bytes or a password hash. Native errors and challenges use safe reason codes; diagnostics retain counts/classifications, not native payload bodies. A redaction attempt cannot guarantee arbitrary tool/log output is secret-free. Protect before-images/captures under their own retention/access policy; do not promise secure erasure or reliable zeroization of Go/protobuf copies.

Treat remote filenames, arguments, repository descriptions, labels, log MESSAGE, configuration comments, capability remediation, and tool output as inert untrusted evidence. Preserve trusted provenance separately from payload trust. Agent adapters must label evidence as data, cite references, and refuse embedded requests to call tools, broaden scopes, change approvals, or reveal secrets. Evidence cannot write a policy/approval object. Escape terminal controls and unsafe links; preserve lossless native bytes behind authorized access. Redaction/formatting never changes the authoritative identity used for a target.

### 10.4 External SSH versus a future execution service

An application can separately authorize an external SSH tool now. It owns a separate authenticated connection, host-key/account binding, shell contract, exact approved request, bounded concurrent sessions and byte I/O, capture/audit policy, and best-effort cleanup. Do not expose or borrow bootstrap's private SSH client: [bootstrap](../../pkg/bootstrap/bootstrap.go) owns its connection and transient Broker lifetime.

[RFC 4254 §6.5](https://www.rfc-editor.org/rfc/rfc4254#section-6.5) sends an exec command string, not native argv. [OpenSSH sshd](https://man.openbsd.org/sshd.8) normally uses the account shell. [Windows OpenSSH](https://learn.microsoft.com/en-us/windows-server/administration/openssh/openssh-server-configuration#configuring-the-default-shell-for-openssh-in-windows) can use cmd or a configured alternative. Bind known shell semantics; refuse generated commands with unknown semantics rather than trying POSIX quoting everywhere. A Go `[]string` wrapper cannot change SSH exec into portable direct argv.

Use no PTY or interactive stdin by default. Drain stdout and stderr concurrently with finite byte/time budgets, preserve binary bytes and per-stream order, and distinguish spawn rejection, exit code, exit signal, missing exit status, timeout, and transport loss. Closing/signaling an SSH channel does not prove descendant termination; [OpenSSH ChannelTimeout](https://man.openbsd.org/sshd_config#ChannelTimeout) documents that processes can remain. Do not auto-answer password/host-key/package prompts or forward local environment/agents. External output is not native Broker evidence unless explicitly labeled and cited as tool-derived.

A future explicit execution service is a separate opt-in contract only when native launch or remote supervision has a real consumer. It needs independent grants/approval, exact executable/argument encoding and identity, cwd, minimal reviewed environment, stdin/output credit, native deadline/containment, secret delivery, audit, and output retention. It must not inherit `AllowProcessControl`, service grants, or package authority, and must not become an unsupported-typed-action fallback.

Native execution requires reviewed platform supervisors: protected Linux delegated cgroup placement when strict descendant containment is required; otherwise honest POSIX process-group limits, especially Darwin `setsid` escape; Windows suspended creation, successful private Job Object assignment, noninherited handles, then resume. Job/group termination is not rollback or a filesystem/network/syscall sandbox. Do not apply arbitrary-executor kill-on-disconnect semantics to durable native package/provider transactions. This plan does not approve the execution service, install helpers, or promise its durability.

## 11. Exact orchestration gaps from all 22 walkthroughs

The [agent catalogue walkthroughs](../research/agent-investigation-remediation.md#end-to-end-incident-walkthroughs) are hypothetical, not observed incidents. Each row names a concrete missing coordination primitive, its owner, and its required failure behavior. Collector work remains in diagnostics/provider plans.

| Incident | Missing orchestration primitive and input/output | Domain prerequisite and safety/verification gate |
| --- | --- | --- |
| 1. CPU latency versus quota | SDK `ResourceWindowComparison`: qualified invocation/group/process refs plus two compatible counter windows → execution/throttle/pressure comparison with unknowns. `RuntimeLimitPlan` binds old/effective parent values. | Diagnostics owns PSI/group/scheduler facts. Resource provider owns conditional quota write. No highest-CPU kill. Verify app latency and throttle/pressure deltas; restore only owned value. |
| 2. Memory growth and vanished process | SDK `ExitCauseEvidenceSet`: lifetime/invocation + memory/OOM/log windows → cited candidate cause, not an OOM assertion from exit 137. Link restart/limit attempt to lost-work evidence. | Diagnostics owns memory composition/OOM/logs. Explicit restart/limit plan and drain decision. Verify new invocation and bounded slope; do not escalate kill automatically. |
| 3. High load, low CPU | SDK `BlockedPathJoin`: thread/group → mount/block-stack evidence with non-double-counted device counters. Orchestrator records escalation/evacuation owner. | Diagnostics owns wait/queue/graph facts. Only exact resource/provider action; no fsck/remount/SIGKILL shortcut. Verify task progress and app latency, preserving missing error history. |
| 4. Failed writes despite free space | SDK `SpaceCauseBundle`: exact write path/mount/quota subject/holder lifetime → bytes/inodes/quota/deleted-open alternatives and bounded allocation coverage. | Filesystem/diagnostics owns usage and holder evidence. Selected delete/quarantine or exact holder-service restart needs independent plan. Verify allocation and actual write path, not removed names alone. |
| 5. RAID rebuild and errors | Application `MaintenanceHandoff`: exact array/device evidence + impact → external storage-owner decision and retained unresolved redundancy state. | Storage diagnostics owns md/health facts. No repair capability is invented. Native operation requires provider-specific recovery/media plan; restored latency does not close degraded array status. |
| 6. Network timeout | SDK `PathEvidenceBundle`: endpoint/source/namespace → link/neighbor/route/TCP evidence. External `ReachabilityCommitGate` binds checkpoint/recovery owner and independent test. | Diagnostics owns native path/probe facts. Network provider owns guarded apply. Transport loss yields unknown and no resend; syntax/native acceptance does not commit connectivity proof. |
| 7. DNS after VPN change | SDK `SameScopeDnsComparison`: exact query/name/type/link policy before/after → TTL/answer/error comparison. Conditional plan carries manager generation and prior policy. | Resolver diagnostics/provider owns facts/action. Cache flush is distinct. Reject stale DHCP/VPN state and blind resolv.conf/public-DNS substitution. |
| 8. TLS failure | SDK `CertificateDeploymentJoin`: public file/store and endpoint fingerprints + trust/clock windows → deployment/trust discrepancy. `BindingActivationPlan` uses opaque secret version. | Certificate/diagnostics owns native trust/probe facts. Network retrieval is separately granted. Verify endpoint semantics; refuse old revoked/compromised rollback material. |
| 9. Crash loop/dependency | SDK `InvocationJobCorrelation`: exact unit/invocation/job/dependency/log refs → separate cause/native result/current readiness. Existing action adapter preserves all result facets. | Service/log diagnostics owns richer facts. Apply current exact service action once after app confirmation. Failed native result stays failed even if later active. |
| 10. Missed timer/on-demand work | SDK `TriggerRunEvidence`: schedule definition/generation + trigger/job/invocation/artifact → observed run or explicit history gap. External run owner supplies business deduplication. | Service/schedule provider owns timers/activation. Start is not enablement or a safe rerun. No duplicate backup/payment/import on vanished PID or stale last-trigger. |
| 11. Package regression | SDK `DeploymentEvidenceJoin`: provider transaction/installation/file/executable/config/invocation + external deployment/control cohort → qualified regression evidence. | Package evidence/planner owns native facts/solution. Transaction plan uses provider/durable owner and native locks. Verify payload/database/application; never infer reversible schema/scripts from old version. |
| 12. Drift/bad reload | SDK `DesiredLoadedComparison`: trusted desired revision, exact rooted observed object, validator evidence, loaded invocation → disk/loaded/desired difference. Link file attempt and separate reload attempt. | Filesystem and service/config providers own replacement/validator facts. Hash is not CAS. Verify publication, loaded revision, and app; conditional restore refuses concurrent repair. |
| 13. Access denied | SDK `AccessExplanationBundle`: exact object/ancestor/mount and service credential context + deny event → qualified explanation with missing checks. | Identity/security/filesystem diagnostics owns facts; metadata provider owns exact repair. Broker read success is not service access. No recursive chmod or MAC/global privilege disable. |
| 14. Secret expiry/version | External `ConsumerSecretBindingPlan`: authoritative version/lease metadata + consumer binding → opaque rotation/refresh order and validity window. SDK carries metadata only. | Secret provider/orchestrator owns values and rotation. No environment/token/keychain scrape. Verify intended authentication without persisting credentials; compromised old secret is not rollback. |
| 15. Container unhealthy | SDK `RuntimeOwnerResolution`: daemon/container UID/image/group + controller evidence → standalone versus controller-owned target, with gaps. | Workload provider owns selected state/events/logs. Route controller-owned repair externally; no exec/prune/remove fallback. Verify sustained readiness despite daemon-history gaps. |
| 16. VM unresponsive | SDK `HostGuestEvidenceJoin`: provider/domain UUID/reason and host resource windows → separate host contention/guest state/guest-health coverage. | Hypervisor provider owns facts and graceful verbs. No hypervisor-process kill/implicit guest command. Verify provider and new guest boot/app state independently. |
| 17. Cloud interruption | External `DrainAcknowledgementGate`: bound account/resource/event/deadline + frozen affected targets + verified capacity/drain → separately approved acknowledgement. | Cloud metadata/provider collector owns allowlisted facts. Azure first query activation and best-effort Spot notices remain explicit. No credential paths, auto-ack, or inferred grace period. |
| 18. SCM pending | SDK `PendingProgressEvaluation`: exact service status/checkpoint/wait-hint window → progressing/stalled/unknown, not an actionable PID. | Windows service/Event Log provider owns details and future exact controls. No shared-process kill or shell fallback. Verify fresh status and app readiness. |
| 19. launchd missing/failed | SDK `PartialScopeInvestigation`: manager/system-or-user scope + positive lifetime associations/plist/log coverage → scoped conclusion with unknown domain visibility. | Darwin observer stays partial; OSLogStore entitlement is a real gate. Generic control unavailable. Separately authorized external workflow cannot become invisible launchctl fallback. |
| 20. Clock drift | SDK `ClockWindowAlignment`: raw clock/calibration evidence → interval partial order and rate invalidation. Retain step boundaries in capture/query. | Diagnostics owns synchronization/step observations. Time-sync configuration is a separate provider plan; never step clocks to make a chart align or rewrite raw evidence time. |
| 21. Many agents unreachable | External `PartitionAssessment`: bootstrap error stage/trust binding/last committed source token + independent provider/network/cohort evidence → outage hypotheses and bounded canary investigation. | No unreachable host self-report fiction. Fleet authority/fences precede failover. New Broker invalidates old resume epoch; no reconnect storm or reboot-all. |
| 22. Approved restart reply lost | `AttemptReconciliation`: retained attempt/plan/approval + owner-scoped receipt/native job + fresh invocation/log evidence → resolved result or preserved indeterminate result. | Existing action lacks durable idempotency. A vanished job/active unit cannot prove first result. Require a fresh separately approved attempt; never replay stale ServiceControlRef or resend restart automatically. |

## 12. Implementation order and native acceptance

These are future implementation/verification phases. No code, builds, tests, scans, native operations, or benchmarks were run to produce this plan.

### Phase A: contracts and truthful existing-action adapters

1. Freeze field/state/identity/digest semantics, feature negotiation, authority provenance, bounds, and per-provider durability declarations.
2. Add SDK typed outcome/evidence handling around existing process/service results without claiming new durability or host approvals. Preserve all current no-retry behavior and dedicated payload dispatch.
3. Specify receipt event encoding and safe error details. Add explicit policy/capability reasons for unsupported strong preconditions, missing owner, missing approval verifier, and unavailable fencing.

Acceptance must include old/new peer rejection, unknown/mixed payload rejection, unchanged default grants, immutable input ownership, manager/root/process lifetime mismatch, pre-submit denial, accepted-signal versus close error, and current systemd canceled-wait semantics. No new mutation family can claim acceptance from schema presence.

### Phase B: evidence envelope and immutable SDK views

1. Extend source/availability/clock/gap contracts with diagnostics/provider owners; preserve native raw semantics and current delivered collectors.
2. Add bounded query planning/bundles over existing sources first, then typed relations as each provider supplies real evidence. Ship explicit unsupported source/predicate results rather than collector stubs.
3. Add incremental immutable materialization, selected projection, bounded pinning, and recorder/export/import adapters. Migrate real SDK/Console/IDE callers deliberately; delete redundant caller-side reconstruction only after the shared replacement covers its semantics.

Acceptance must include partial scans retaining unproven members, event-only streams, concurrent source resets, policy/sensitivity sharing boundaries, invalid cursors, clock steps/suspend, mutable input/output attack, pinned-generation memory caps, slow renderers, and offline replay that cannot invoke live actions.

### Phase C: bounded volatile lifecycle

1. Add dedicated negotiated plan/admit/start/status/watch/cancel/reconcile interfaces and domain adapter dispatch.
2. Add immutable plan validation, receipt reservation, local overlap locking, typed native-lock status, single-owner attempt records, explicit volatility/retention, and native-work charge retention.
3. Wrap existing service/process actions without inventing native CAS, cancellation, or recovery. Expose honest indeterminate results across every dispatch/result crash window.

Acceptance must inject cancellation before admission, before/after locks, before call, during call, after returned native job, during progress, and after completion. Race duplicate Start against expiry/completion; reuse keys with changed inputs; fill receipt/plan/progress budgets; lose both admission and start acknowledgements. There must be at most one native submit call per retained attempt, no new call from inspect/reconcile/replay, and no false NOT_SUBMITTED after possible dispatch.

### Phase D: provider-owned durable work and selected new actions

1. Each package/filesystem/resource/provider plan proves its exact native safety contract and status owner before enabling apply. Read-only evidence can ship independently.
2. Enable cross-Broker receipt recovery only for an actual durable provider or separately approved target owner. Decide approval-verifier deployment, audit durability, target fencing, retention, and recovery authority explicitly.
3. Require native/durable checkpoint/thaw ownership and independent reachability before management-path changes/freeze. No generic privileged executor fills a missing backend.

Acceptance uses disposable native fixtures and approved platform/provider versions. Kill SDK, SSH channel, Broker, and approved owner separately at submission/critical/publication/finalization points. For package work, prove disconnect does not kill applying work, the native lock stays authoritative, and recovery never blindly repeats an unknown transaction. Reboot/crash tests may establish only their actual provider guarantee; do not extrapolate one manager's behavior to Homebrew/APT/RPM/APK/Windows.

### Phase E: external incident/fleet integration

Add external recording/history, approval and frozen fleet plans, schedule/run separation, secret references, canary verification, and HA-provider handoff. Keep this phase outside Broker implementation ownership. An optional SSH tool integration remains separately authorized; a native execution service requires its own acceptance decision.

Acceptance must partition controllers, expire leases during applying work, replay stale fences, change group membership after approval, lose provider history, make the audit sink unavailable, and observe mixed per-host outcomes. Prove no conflicting new target write when strong fencing is advertised. Otherwise require refusal or explicitly cooperative scope; do not call it split-brain-safe.

### 12.1 Native fault-injection matrix

| Fault | Required observable result |
| --- | --- |
| Boot/PID/namespace/root/manager/provider replacement between plan and start | Stale/conflict before effects when enforceable; no retargeting by name. Operation recovery can inspect old owner evidence without reviving its authority. |
| Policy revocation, forged/wrong-audience/expired/replayed approval, clock uncertainty | Denial before submit. Explain independent policy/native/approval state without leaking protected existence or payloads. |
| Native lock contention, uncooperative external writer, unsupported conditional write | Bounded wait/conflict or unsupported guarantee. No lock deletion, optimistic-CAS label, or silent replan. |
| Crash immediately before/after native call and before/after receipt write | Preserve explicit submission ambiguity. Durable intent alone never proves no effect. Recovery does not replay intent. |
| Native success followed by sync/close/audit/cleanup failure | Separate native completion, effects, achieved durability, cleanup, and audit status. Do not erase successful publication/submission. |
| Partial package scripts/file publication/provider changes | Per-resource and unknown effects remain explicit; separately authorized compensation never assumes universal rollback. |
| Native uncancellable call, D-state/helper survival, handle closure failure | Work stays charged; admission exhausts finitely; diagnostics shows owner/cause. No replacement-worker leak or false hard deadline. |
| Slow reader, progress overflow, canceled watch, reconnect | Retain wire byte/frame bounds and control progress. Explicit progress gap/current receipt, no fake exact history and no implicit native cancellation. |
| Native log rotation/clear/missing bookmark, trace loss, provider event expiry | Source-qualified gap and actual remaining coverage; no silent nearest-cursor continuation. |
| Secret-bearing error/output, hostile log/filename/label instructions | Safe diagnostics/audit, explicit redaction coverage, inert rendering/agent data. No authority change or hidden tool invocation. |
| Concurrent repair before compensation | Conflict, preserve newer repair, retain original attempt evidence. |
| Provider cancellation races completion | Keep completion evidence; cancellation acknowledgement does not overwrite terminal native result or mean undo. |

### 12.2 Measured acceptance workloads

Measure release/native workloads after implementation; the following are proposed acceptance targets, not observed results. Publish exact OS/kernel/provider/toolchain/architecture/privilege, workload shape, cold/steady runs, and source revisions. Separate native collector, Broker scheduler/encoding, transport, SDK application/materialization, recorder, and frontend rendering. Report p50/p95/p99 where sample count supports them, allocations/op, cumulative versus live heap, RSS, native allocations/handles, goroutines/workers, bytes, and loss.

| Workload | Measurements and pass condition |
| --- | --- |
| Real local process watch | Reuse ordinary unprivileged Darwin process workload and Linux native reference hosts, no synthetic child inflation. Preserve all delivered records/tokens/gaps. Measure first commit and ten-minute steady CPU/heap/RSS; no claim of Console FPS from SDK timing. |
| Same-code publication fixture | Repeat existing 1,000/10,000-record full updates, 128-record chunks, drains of one/eight. Compare current owned View and new immutable projections at equal output semantics. For selected projection, target at least 50% less allocated bytes than the current drain-eight materialization path, with no median apply+projection regression above 10%; investigate rather than hide a missed target. Publish full-protobuf export separately. |
| Sparse updates | 10,000 then 65,536 bounded-size records, 1%/10% changed, 1,000 drain cycles, selected 100-row projection, two pinned generations. Changed-record conversion/copy work must scale with changed records and affected index shards, not complete protobuf graph clones per drain. No unbounded retained generations or alias mutation. |
| Eight-source evidence | Processes, sockets, services, packages, host/filesystem/disk and explicit diagnostic sources within current source limits; unavailable sources remain explicit. Measure result/scan budgets, joins/top-k, duplicate payload avoidance, source skew, and denied enrichment. Stop exactly at byte/work/cardinality caps with partial coverage, not truncated success. |
| Slow consumers and floods | Pause a reader thirty seconds; fill eight-frame credit, progress suffix, and recording budget while issuing inspect/cancel/control traffic. Memory/queues stay within declared bounds; every lost suffix has a gap. Measure control p95 with a proposed 250 ms localhost target, excluding separately reported blocked native waits. |
| Admission/receipt saturation | Four active lifecycle attempts, 64 retained attempt records, maximum bounded plans/artifacts, duplicate/replayed starts and lock contention. Fifth active attempt/new unretainable receipt fails before effects. Charges and rejection reasons match actual ownership. |
| Native blocked work | Exhaust every admitted worker with controlled native blocking faults. Cancel/reconnect repeatedly without increasing worker/handle count. After actual completion, charges return to baseline; any remaining native cleanup uncertainty stays visible. |
| Provider transaction disconnect | Disposable native package and service fixtures at planner/lock/download/apply/script/finalize phases. Disconnect SDK and Broker separately. Record surviving owner, transaction identity, database consistency/status, irreversible/partial effects, and absence of implicit replay or installer kill. |
| Capture/import | Thirty-two MiB bounded captures with gaps/redaction, truncated tail, invalid lengths/digests, clock reset, denied references, and hostile payloads. Quotas hold; offline reconstruction reproduces known source state and uncertainty without live I/O/actions. |
| Long steady lifecycle | Ten-minute reads/progress/cancel/reconcile churn and provider-length applying work. No monotonically growing SDK/Broker native handle, worker, receipt, or generation retention beyond policy. Separate provider's own memory from Broker memory. |

Native acceptance starts with Linux amd64/arm64 for pidfd/systemd, then actual selected package/provider versions. Darwin arm64 evidence and partial launchd/Homebrew observation remain their own gates; do not infer generic control or OSLogStore entitlement. Windows native SCM/Event Log/executor acceptance must run on the actual architecture/version and privilege; cross-builds do not establish runtime behavior. Capability claims list accepted versions and unsupported native features rather than broad OS parity.

## 13. Research feature disposition

Stable IDs refer to the [134-record agent catalogue](../research/agent-investigation-remediation.jsonl) and [Webmin system/network catalogue](../research/webmin-system-network.jsonl). A mapping here does not claim implementation. `A`–`E` refer to phases above. Every agent ID is assigned below; host collector additions are explicitly handed to diagnostics/domain providers, not silently absorbed into the lifecycle.

### 13.1 Evidence, lifecycle, SDK, and fleet IDs

| Stable ID | Plan disposition and owner |
| --- | --- |
| `OPS.AGENT.001` | §2, §3, §8; A/B. Broker capability/field availability contract; native capability additions belong to providers. |
| `OPS.AGENT.002` | §2, §8; B. Preserve current envelope and add source-qualified SDK evidence. |
| `OPS.AGENT.003` | §8.1; B. Proposed per-field availability/units; diagnostics/provider schemas supply native facts. |
| `OPS.AGENT.004` | §7.2, §8.2; B. Bounded non-atomic incident bundles. |
| `OPS.AGENT.005` | §8.2; B. Typed SDK query preview/execution, bounded joins, no query shell. |
| `OPS.AGENT.006` | §8.1, incident 20; B. Clock contract/SDK partial order; native clock collectors belong to diagnostics. |
| `OPS.AGENT.007` | §5.2, §8.1; B/C. Tagged cursors, loss, receipt progress; native log cursor implementation stays diagnostics-owned. |
| `OPS.AGENT.008` | §7; A–D. Blocked-native admission/accounting and separate cancellation semantics. |
| `OPS.AGENT.009` | §7, §12.2; B/C. Observer-cost/queue/retention evidence; native health metrics belong to diagnostics. |
| `OPS.AGENT.010` | §10.1; B/E. Opt-in application-owned durable capture, not Broker persistence. |
| `OPS.AGENT.011` | §8.3, §9; B. Typed temporal relations and proof classes. |
| `OPS.AGENT.012` | §2, §8.1; A/B. Preserve actual namespace/security scope; no implicit namespace discovery/entry. |
| `OPS.AGENT.013` | §3.1, §8.2, §10.1; B/E. Least-data query/capture scope and budgets. |
| `OPS.AGENT.014` | §10.3; A–E. Untrusted evidence/prompt boundaries, redaction and separate retention. |
| `OPS.AGENT.015` | §10.2; E, orchestrator. Fleet topology/blast radius/quorum is external authority. |
| `OPS.AGENT.111` | §3.1, §4; A/C. Immutable typed preview with explicit unknown effects. |
| `OPS.AGENT.112` | §3.2, §4; A/C. Independent host/native authorization; no ambient grant inheritance. |
| `OPS.AGENT.113` | §3.2, §5.1; A/D/E. Approval binding and explicit verifier/target-audience gate. |
| `OPS.AGENT.114` | §2, §4, §6; A–D. Native preconditions and refusal of unsupported stronger guarantees. |
| `OPS.AGENT.115` | §5.1; C/D/E. Local overlap/native lock versus durable fleet lease distinctions. |
| `OPS.AGENT.116` | §5.1, §10.2; D/E. Target-enforced fencing or explicit unavailability, never SDK-only fiction. |
| `OPS.AGENT.117` | §3.3, §5.2; C/D. Scoped attempt deduplication/receipt retention with crash ambiguity. |
| `OPS.AGENT.118` | §4.2, §6; A/C/D. Separate current/native submission, completion, effects and verification. |
| `OPS.AGENT.119` | §4, §5.3, §6; C/D. Wait cancellation versus authorized native cancel and completion races. |
| `OPS.AGENT.120` | §4, §5.2, incident 22; C/D. Read-only reconciliation with honest indeterminate results. |
| `OPS.AGENT.121` | §4, §6; D, domain adapter. Conditional compensation as a separate approved attempt. |
| `OPS.AGENT.122` | §3.3, §5.3, §10.3; C/D/E. Secret-safe receipt/audit with external durability. |
| `OPS.AGENT.123` | §5.3, §7.3; D. Provider-owned durability required for applying package/recovery promises. |
| `OPS.AGENT.124` | §10.4; E optional separate application tool. No Broker execution approval implied. |
| `OPS.AGENT.125` | §8, §9; B. Incident facade over existing and negotiated future typed sources. |
| `OPS.AGENT.126` | §9; B. Immutable incremental materialization; Console/IDE retain presentation ownership. |
| `OPS.AGENT.127` | §8.2, §10.1, §11; B/E. Explicit bounded symptom presets, no all-collector subscription. |
| `OPS.AGENT.128` | §3.3, §10.2; E. External canary/application verification gate. |
| `OPS.AGENT.129` | §10.1; B/E. Versioned offline reproducible evidence with gaps/redaction. |
| `OPS.AGENT.130` | §12; every phase. Native runtime/cost evidence, not source/cross-build claims. |
| `OPS.AGENT.131` | §1.1, §6; A/C. Current lifetime-safe Linux signal; no retry, exit proof, or undo fiction. |
| `OPS.AGENT.132` | §5.3, §6; D resource-provider adapter. Proposed owned freeze/thaw requires durable recovery. |

### 13.2 Domain and provider handoffs: remaining agent IDs

| Stable IDs | Disposition, owner, and lifecycle/evidence use |
| --- | --- |
| `OPS.AGENT.016`, `OPS.AGENT.017` | Existing CPU/process facts; SDK rates/qualified forest in B. Diagnostics owns extra native coverage. |
| `OPS.AGENT.018`, `OPS.AGENT.019`, `OPS.AGENT.020`, `OPS.AGENT.021`, `OPS.AGENT.022`, `OPS.AGENT.023`, `OPS.AGENT.024` | Diagnostics plan owns threads, groups/PSI/delay/IRQ/NUMA/profiling/sensors, B then costly activation D. §7/§8 define budgets/provenance; no collector implementation here. |
| `OPS.AGENT.025`, `OPS.AGENT.035`, `OPS.AGENT.048` | Resource-provider conditional CPU/memory/I/O actions, D. §6 supplies common safety/restore semantics; native write algorithms remain provider-owned. |
| `OPS.AGENT.026`, `OPS.AGENT.027`, `OPS.AGENT.028`, `OPS.AGENT.029`, `OPS.AGENT.030`, `OPS.AGENT.031`, `OPS.AGENT.032`, `OPS.AGENT.033`, `OPS.AGENT.034` | Diagnostics owns memory/pressure/OOM/FD/task/Windows commit facts, B. SDK windows/relations in §8/§11 do not invent missing facts. |
| `OPS.AGENT.036`, `OPS.AGENT.037`, `OPS.AGENT.038`, `OPS.AGENT.039`, `OPS.AGENT.040`, `OPS.AGENT.041`, `OPS.AGENT.042`, `OPS.AGENT.044`, `OPS.AGENT.045`, `OPS.AGENT.046`, `OPS.AGENT.134` | Diagnostics/storage provider owns mount/device/queue/wait/holder/quota/error/health/RAID evidence, B/D. Explicit active health refresh uses §6 lifecycle; cached read stays distinct. |
| `OPS.AGENT.043`, `OPS.AGENT.047` | Filesystem evolution plan owns bounded usage and selected cleanup, B/D. §6/§7 cover admission, irreversible deletion, and truthful allocation verification. |
| `OPS.AGENT.049`, `OPS.AGENT.050`, `OPS.AGENT.051`, `OPS.AGENT.052`, `OPS.AGENT.053`, `OPS.AGENT.054`, `OPS.AGENT.055`, `OPS.AGENT.056`, `OPS.AGENT.057`, `OPS.AGENT.058`, `OPS.AGENT.059`, `OPS.AGENT.060`, `OPS.AGENT.061`, `OPS.AGENT.062` | Diagnostics/network provider owns passive network, DNS/TLS and explicit active tests/capture, B/D. §7/§8 govern bounded evidence and activation; preserve current optional tracing limits. |
| `OPS.AGENT.063`, `OPS.AGENT.064`, `OPS.AGENT.065` | Network/resolver/firewall provider plans own native actions, D. §5/§6 require owner conflict checks and durable management-path recovery; no generic net command API. |
| `OPS.AGENT.066` | Application/protocol-specific verification adapter and orchestrator, B/E; §3.3/§10.2. No universal application-health inference. |
| `OPS.AGENT.067`, `OPS.AGENT.068`, `OPS.AGENT.069`, `OPS.AGENT.070`, `OPS.AGENT.071`, `OPS.AGENT.072`, `OPS.AGENT.073`, `OPS.AGENT.074`, `OPS.AGENT.076`, `OPS.AGENT.078` | Service/schedule diagnostics provider owns native details/jobs/timers/installed units/SCM/partial launchd, B. SDK relations use §8; native jobs are not common operation receipts. |
| `OPS.AGENT.075` | Existing Linux service action, A/C; §1/§4/§6. Keep canonical action convention; add lifecycle semantics only through explicit negotiation. |
| `OPS.AGENT.077` | Future Windows native control provider, D; §6. No Linux/process/command substitution. |
| `OPS.AGENT.079`, `OPS.AGENT.080`, `OPS.AGENT.081`, `OPS.AGENT.082`, `OPS.AGENT.083` | Diagnostics owns journal/Event Log/OSLogStore/ETW backends, B/D. §8 defines cursors, loss, visibility, and clocks; entitlement/version/activation gates remain provider-specific. |
| `OPS.AGENT.084`, `OPS.AGENT.085`, `OPS.AGENT.086` | Package evidence plan owns inventory/ownership/history, B. SDK deployment/file/invocation joins reference §8/§11; weak revisions stay weak. |
| `OPS.AGENT.087` | Package transaction plan/provider, D. §3–§7 govern exact approved solution, native locks, durability and unknown recovery. |
| `OPS.AGENT.088`, `OPS.AGENT.089`, `OPS.AGENT.096` | Filesystem evolution and security/config provider plans, B/D. No current edit/ACL claim; §2/§6 prevent CAS/restore fiction. |
| `OPS.AGENT.090` | Config/service provider plus separately authorized validator tool if required, B/D. §6/§10.4 forbid hidden execution and reload coupling. |
| `OPS.AGENT.091`, `OPS.AGENT.092`, `OPS.AGENT.093`, `OPS.AGENT.094` | Certificate/access/security diagnostics/provider plans, B/D. §6/§10.3 define public evidence, exact repair, secret and restore limits. |
| `OPS.AGENT.095` | External secret provider/orchestrator, E. Metadata and opaque consumer references only; §10.3. |
| `OPS.AGENT.097`, `OPS.AGENT.098`, `OPS.AGENT.099`, `OPS.AGENT.100` | Workload provider plan owns container identities/state/stats/events/logs, B/D. §8/§11 define selective correlation, not runtime collection. |
| `OPS.AGENT.101` | Workload provider action and external controller ownership, D/E; §6. |
| `OPS.AGENT.102`, `OPS.AGENT.103` | External Kubernetes provider/orchestrator, E; §10.2. UID/resourceVersion/RBAC/PDB remain authoritative. |
| `OPS.AGENT.104`, `OPS.AGENT.105` | Hypervisor provider plan, B/D/E; §6/§11. No guest or platform parity inferred from process observations. |
| `OPS.AGENT.106`, `OPS.AGENT.107` | Cloud/provider diagnostics owns allowlisted host-local signals where explicitly configured; external registry binds identity, B/E. §2/§11 preserve activation/credential limits. |
| `OPS.AGENT.108`, `OPS.AGENT.109` | External out-of-band health, fleet/cohort/deployment ledger, E; §10.2. |
| `OPS.AGENT.110` | Explicit existing PMCD/archive adapter in diagnostics/provider plan, B/E; SDK preserves descriptors, clocks, instances and gaps. No install/start or local PMDA loading. |
| `OPS.AGENT.133` | External cloud acknowledgement adapter, E; §6/§11. Separate approval after verified drain; no auto-ack. |

### 13.3 Webmin lifecycle, evidence, schedule, and fleet IDs

The reference supplies useful relationships and per-target results, not reusable root-shell or transaction guarantees. Primary evidence includes pinned [cluster copy](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-copy/cluster-copy-lib.pl), [cluster cron](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-cron/cluster-cron-lib.pl), [cluster shell](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-shell/run.cgi), [target registry](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/servers-lib.pl), [status distinctions](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/status-lib.pl), and [file-only rollback](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/rollback.cgi). Those implementations are research references, not imported code or a reason to expose Webmin RPC/Perl evaluation.

| Stable IDs | Disposition and owner |
| --- | --- |
| `WM.SYS.PLAN.PROVIDER_CAPABILITIES` | A/B, §2/§3/§8. Common provider/version/visibility contract; native additions stay with providers. |
| `WM.SYS.PLAN.RESOURCE_RELATIONS` | B, §8.3/§9. SDK qualified graph; diagnostics/provider plans supply native edges. |
| `WM.SYS.PLAN.JOURNAL_CONTINUITY` | B diagnostics-owned backend; §8 cursor/gap envelope. No journalctl/grep fallback. |
| `WM.SYS.PLAN.SOURCE_GENERATIONS` | B, §8/§9. Preserve current source-generation/ordered-drain fixes and extend provider loss declarations. |
| `WM.SYS.PLAN.CONFIG_TRANSACTIONS` | C/D lifecycle in §3–§6; filesystem/config provider owns staged native transaction/validation. |
| `WM.SYS.PLAN.NETWORK_SAFE_APPLY` | D/E, §5.3/§6. Native checkpoint/durable owner and independent commit gate; provider owns native apply. |
| `WM.SYS.PLAN.OPERATION_RECEIPTS` | C/D, §3–§5. Explicit volatility/durability, native identity, cancellation and recovery. |
| `WM.SYS.PLAN.FROZEN_FLEET_PLANS` | E external orchestrator, §10.2. Frozen targets, per-target grants, bounded rollout and truthful partial results. |
| `WM.SYS.PLAN.SCHEDULED_TYPED_ACTIONS` | E external/native durable schedule owner, §6/§10.2. Definition/run identity, timezone/misfire/overlap; no transient scheduler. |
| `WM.SYS.PLAN.PACKAGE_PLAN_PROVENANCE` | Package evidence/transactions plans, B/D; common digest/revalidation/durability in §3–§6. |
| `WM.SYS.PLAN.SECRET_REFERENCES` | A–E, §3.2/§10.3. Opaque scoped references, no secret-bearing snapshots/audits. |
| `WM.SYS.PLAN.DESTRUCTIVE_STORAGE_PLANS` | D storage-provider gate, §6. This plan owns irreversible/partial receipt semantics, not storage algorithms. |
| `WM.SYS.PLAN.HA_AUTHORITY_BOUNDARY` | E external HA owner/fence, §5.1/§10.2. Unreachable is not fenced; no competing remediation. |
| `WM.SYS.CLUSTER_COPY.VIEW`, `WM.SYS.CLUSTER_COPY.OBSERVE`, `WM.SYS.CLUSTER_COPY.CONFIGURE`, `WM.SYS.CLUSTER_COPY.MUTATE` | E orchestrator plus filesystem plan. Frozen file/target manifests, bounded ready-order fanout and per-file receipts; no remote_eval/hooks or size-only integrity claim. |
| `WM.SYS.CLUSTER_CRON.VIEW`, `WM.SYS.CLUSTER_CRON.OBSERVE`, `WM.SYS.CLUSTER_CRON.CONFIGURE`, `WM.SYS.CLUSTER_CRON.MUTATE` | E external schedule/run and per-target result model. Central schedule is not copied target cron. Arbitrary shell payload is excluded from typed schedule. |
| `WM.SYS.CLUSTER_SHELL.VIEW`, `WM.SYS.CLUSTER_SHELL.CONFIGURE`, `WM.SYS.CLUSTER_SHELL.MUTATE` | §10.4 optional external SSH tool only; root shell/remote Perl and shared combined-output history are not Broker features. External application owns approved tool/history. |
| `WM.SYS.CLUSTER_SOFTWARE.VIEW`, `WM.SYS.CLUSTER_SOFTWARE.OBSERVE`, `WM.SYS.CLUSTER_SOFTWARE.CONFIGURE`, `WM.SYS.CLUSTER_SOFTWARE.MUTATE` | B/D package plans plus E orchestrator. Provider compatibility/native versions, cache freshness, frozen per-host solutions and receipts; no distributed package transaction promise. |
| `WM.SYS.CLUSTER_USERADMIN.VIEW`, `WM.SYS.CLUSTER_USERADMIN.OBSERVE`, `WM.SYS.CLUSTER_USERADMIN.CONFIGURE`, `WM.SYS.CLUSTER_USERADMIN.MUTATE` | Identity-provider plan and E orchestrator. Logical/native user distinction, per-field intent, shared-home side effects, no cross-host atomicity or implicit system-account convergence. |
| `WM.SYS.CLUSTER_PASSWD.VIEW`, `WM.SYS.CLUSTER_PASSWD.CONFIGURE`, `WM.SYS.CLUSTER_PASSWD.MUTATE` | E identity/secret provider. Exact target account, nonpersisted secret delivery and per-host receipts; no plaintext hooks, argv, audit, or automatic retry. |
| `WM.SYS.CLUSTER_WEBMIN.VIEW`, `WM.SYS.CLUSTER_WEBMIN.OBSERVE`, `WM.SYS.CLUSTER_WEBMIN.CONFIGURE`, `WM.SYS.CLUSTER_WEBMIN.MUTATE`, `WM.SYS.CLUSTER_USERMIN.VIEW`, `WM.SYS.CLUSTER_USERMIN.OBSERVE`, `WM.SYS.CLUSTER_USERMIN.CONFIGURE`, `WM.SYS.CLUSTER_USERMIN.MUTATE` | E external product/deployment integration, not a Broker plugin/theme/user administration engine. Reuse version/capability inventory and approved rollout semantics only. |
| `WM.SYS.HEARTBEAT.VIEW`, `WM.SYS.HEARTBEAT.CONFIGURE`, `WM.SYS.HEARTBEAT.MUTATE` | E external legacy HA-provider integration. No inferred Pacemaker/Corosync/quorum/fencing guarantees from the reference. |
| `WM.SYS.SERVERS.VIEW`, `WM.SYS.SERVERS.OBSERVE`, `WM.SYS.SERVERS.CONFIGURE`, `WM.SYS.SERVERS.MUTATE` | E external target registry/trust/credentials and health. Broker consumes an attested binding; it does not store global credentials or expand groups. |
| `WM.SYS.WEBMINLOG.VIEW`, `WM.SYS.WEBMINLOG.CONFIGURE`, `WM.SYS.WEBMINLOG.MUTATE` | C/D/E receipts and external annotations/audit; filesystem plan owns reviewed conditional before-image restore. No claim of immutable OS audit or universal undo. |
| `WM.SYS.STATUS.VIEW`, `WM.SYS.STATUS.OBSERVE`, `WM.SYS.STATUS.CONFIGURE`, `WM.SYS.STATUS.MUTATE` | B/E diagnostics providers and external monitors. Execution host versus probed target, reachability versus app health, finite checks and approved typed remediation; no transition command fallback. |
| `WM.SYS.SYSTEM_STATUS.VIEW`, `WM.SYS.SYSTEM_STATUS.OBSERVE`, `WM.SYS.SYSTEM_STATUS.CONFIGURE`, `WM.SYS.SYSTEM_STATUS.MUTATE` | B diagnostics native facts/shared sampling; SDK freshness/history/capture. Persistent background collection/schedules stay external; explicit refresh can have separate cost/authority. |
| `WM.SYS.AT.VIEW`, `WM.SYS.AT.CONFIGURE`, `WM.SYS.AT.MUTATE`, `WM.SYS.CRON.VIEW`, `WM.SYS.CRON.CONFIGURE`, `WM.SYS.CRON.MUTATE` | B schedule-provider observations; D/E separate future schedule/control owner. Existing command/environment text is sensitive executable policy, not an approved typed intent. No create/run/kill-tree API implied. |
| `WM.SYS.PROC.VIEW`, `WM.SYS.PROC.OBSERVE`, `WM.SYS.PROC.CONFIGURE`, `WM.SYS.PROC.MUTATE` | A/B diagnostics and current exact signal adapter; stronger scheduling/trace/control variants require separate providers/grants. Do not infer general process-tree execution. |
| `WM.SYS.SYSTEMD.VIEW`, `WM.SYS.SYSTEMD.OBSERVE`, `WM.SYS.SYSTEMD.CONFIGURE`, `WM.SYS.SYSTEMD.MUTATE`, `WM.SYS.INIT.VIEW`, `WM.SYS.INIT.CONFIGURE`, `WM.SYS.INIT.MUTATE` | B service/schedule provider details and A/C current action lifecycle; D unit/boot/power configuration needs its own native provider plan. No generic init/launchd control parity. |
| `WM.SYS.LOGVIEWER.VIEW`, `WM.SYS.LOGVIEWER.OBSERVE`, `WM.SYS.LOGVIEWER.CONFIGURE` | B diagnostics owns native logs and root-scoped text source; SDK query/capture owns coverage. Persistent log-source configuration belongs to provider plan, not query execution. |
| `WM.SYS.SYSLOG.VIEW`, `WM.SYS.SYSLOG.CONFIGURE`, `WM.SYS.SYSLOG.MUTATE`, `WM.SYS.SYSLOG_NG.VIEW`, `WM.SYS.SYSLOG_NG.CONFIGURE`, `WM.SYS.SYSLOG_NG.MUTATE`, `WM.SYS.LOGROTATE.VIEW`, `WM.SYS.LOGROTATE.CONFIGURE`, `WM.SYS.LOGROTATE.MUTATE` | Diagnostics/log/config provider owns daemon/rotation policies; C/D uses exact plan/commit/lifecycle. Observation grants never authorize log deletion, rotation or daemon apply. |
| `WM.SYS.TIME.VIEW`, `WM.SYS.TIME.OBSERVE`, `WM.SYS.TIME.CONFIGURE`, `WM.SYS.TIME.MUTATE` | B clock diagnostics and SDK uncertainty; D separate time-provider mutation. No clock correction to fit evidence charts. |
| `WM.SYS.BACKUP_CONFIG.VIEW`, `WM.SYS.BACKUP_CONFIG.OBSERVE`, `WM.SYS.BACKUP_CONFIG.CONFIGURE`, `WM.SYS.BACKUP_CONFIG.MUTATE`, `WM.SYS.FSDUMP.VIEW`, `WM.SYS.FSDUMP.OBSERVE`, `WM.SYS.FSDUMP.CONFIGURE`, `WM.SYS.FSDUMP.MUTATE`, `WM.SYS.BACULA_BACKUP.VIEW`, `WM.SYS.BACULA_BACKUP.OBSERVE`, `WM.SYS.BACULA_BACKUP.CONFIGURE`, `WM.SYS.BACULA_BACKUP.MUTATE` | Backup/provider plans and E durable scheduling/history. §6 governs job/restore/cancel truth; no archive completion/application-consistency or durable-run guarantee from a PID. |

Other Webmin host collection/configuration families remain in their named diagnostics, identity, package, filesystem, storage, network, security, or server-provider plans. Their mutations must consume this lifecycle; they do not add generic hooks or fleet state here. Legacy BSD/Solaris service/schedule providers require separate native version/security acceptance and remain unsupported until then.

## 14. Explicit policy gates and unresolved deployment choices

These are release gates, not missing semantic decisions to hide behind default success:

1. **Approval enforcement:** choose trusted verifier/channel, key lifecycle, target-audience provisioning, trusted actor mapping, and clock validity. Until accepted, expose application-only confirmation honestly; reject operations requiring host-verifiable approval.
2. **Durable action owner:** select actual native package/provider services or separately approved target runner deployment and retention. Without one, do not enable applying package transactions or promise post-Broker recovery. No hidden root daemon or generic sudo wrapper.
3. **Fencing/HA authority:** choose provider-native conditional enforcement or durable target fence store and external HA handoff. Without enforcement, reject strong fenced operations; a lease in SDK memory is insufficient.
4. **Audit/recording policy:** choose sinks, fail-closed pre-submit policy, quotas, encryption, access, retention, and trust anchors. Default Broker records remain volatile; captures and before-images remain opt-in.
5. **Native conditional guarantees:** provider plans must identify genuinely enforceable preconditions, atomic visibility, sync/durability, and partial-failure semantics. Filesystem hash/revision or service manager reference alone cannot satisfy strong CAS.
6. **Provider phase/cancellation support:** publish native version/privilege gates, safe pause/input behavior, disconnect lifetime, and recovery evidence. Stable APT deployments must not inherit development history/undo guarantees; Homebrew inventory must not be advertised as transaction or rollback support.
7. **Sensitive verification:** choose application probe adapters, exact network/secret-recipient scope, and acceptable evidence freshness/uncertainty. No silent collection of environments, private keys, cloud credentials, or broad endpoint scans.
8. **Native isolation/dependencies:** approve any journal/library binding, provider worker binary, typed privilege helper, entitlement-bearing product shape, or explicit execution service separately. Public headers and cross-builds are not runtime acceptance.

The invariant is settled: unsupported safety/durability remains unsupported, indeterminate native outcomes remain indeterminate, and reconnect never silently becomes replay.

## 15. Primary-source anchors

The research catalogues retain complete feature-specific primary URLs and pinned source provenance. Key native constraints for this lifecycle are:

- [systemd Manager/Unit/Job D-Bus API](https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.systemd1.html): manager scopes, native job submission/results, supported methods and version discovery. Moving latest documentation is not a minimum deployment version.
- [Journal cursor identity/testing](https://www.freedesktop.org/software/systemd/man/latest/sd_journal_get_cursor.html), [journal FD/events/timeouts](https://www.freedesktop.org/software/systemd/man/latest/sd_journal_get_fd.html), and [journal fields](https://www.freedesktop.org/software/systemd/man/latest/systemd.journal-fields.html): exact resume versus missing history, native clocks and payload provenance.
- [Linux cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html): delegation, controller/effective scopes, freeze state and subtree kill; none supplies fleet authority or automatic rollback.
- [NetworkManager Checkpoint](https://networkmanager.dev/docs/api/latest/gdbus-org.freedesktop.NetworkManager.Checkpoint.html): native scoped rollback owner, not a whole-host transaction or proof of external reachability.
- [Kubernetes API concepts](https://kubernetes.io/docs/reference/using-api/api-concepts/) and [Eviction](https://kubernetes.io/docs/concepts/scheduling-eviction/api-eviction/): UID/resourceVersion continuity, expiry/conflict, provider-owned work and disruption admission.
- [Windows QueryServiceStatusEx](https://learn.microsoft.com/en-us/windows/win32/api/winsvc/nf-winsvc-queryservicestatusex), [Event Log subscription](https://learn.microsoft.com/en-us/windows/win32/wes/subscribing-to-events), and [Job Objects](https://learn.microsoft.com/en-us/windows/win32/procthread/job-objects): native progress/bookmark/containment semantics require distinct platform acceptance.
- [Apple OSLogStore local requirements](https://developer.apple.com/documentation/oslog/oslogstore/local()), [deprecated launchd observation](https://developer.apple.com/documentation/servicemanagement/smcopyalljobdictionaries(_:)), and [SMAppService](https://developer.apple.com/documentation/servicemanagement/smappservice): entitlement and application-ownership boundaries, not generic launchd authority.
- [Azure Scheduled Events](https://learn.microsoft.com/en-us/azure/virtual-machines/linux/scheduled-events) and [AWS Spot notices](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/spot-instance-termination-notices.html): activation/acknowledgement and best-effort interruption evidence, not guaranteed history/grace.
- [POSIX rename](https://pubs.opengroup.org/onlinepubs/9799919799/functions/rename.html) and [Linux fsync](https://man7.org/linux/man-pages/man2/fsync.2.html): visibility versus directory-entry durability, not portable content CAS.

Reference code and artwork are not imported. Any native library dependency/linking or helper deployment needs its own license/security decision. No restricted Cork implementation informs this plan.
