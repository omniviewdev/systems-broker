# Native management implementation plans

These are **implementation plans, not implemented APIs or enabled capabilities**. The delivered baseline is recorded in [platform support](../platform-support.md) and [local evidence](../evidence/local-darwin-performance.json). Broader work follows the [management roadmap](../management-roadmap.md), the fixed [ownership decision](../server-management-architecture.md) and the [source catalogue](../research/README.md).

Implementation has started. The [delivery ledger](../implementation-progress.md) separates accepted read-only milestones from remaining plan work; the table below describes full workstream scope, not a claim that every proposed API is already available.

Sol subagents planned separate resource domains. Each plan specifies current cut points, proposed typed contracts, native platform/version boundaries, identity, authority, bounded work, failure semantics, SDK/frontend consequences, implementation phases, feature-ID traceability and future native acceptance. No plan performed package changes, host scans, service actions or privileged operations.

## Choose a bounded workstream

| Plan | Owns | Boundary |
| --- | --- | --- |
| [Package evidence and catalogues](package-evidence-catalogues.md) | Provider instances, installed identities, dependencies, ownership, provenance, available software, cached candidates and native comparisons | Offline inventory stays offline; catalogue evidence does not authorize refresh or installation |
| [Native package transactions](native-package-transactions.md) | Explicit refresh/download, repositories/trust, solver plans, install/update/remove/repair and provider-specific recovery | Native scripts, locks, lifetime and irreversible effects remain visible; no universal rollback |
| [Filesystem convergence and edits](filesystem-convergence-edits.md) | Lazy root-scoped navigation, native metadata watches/reconciliation and separately authorized conditional regular-file edits | No full-tree cache, hidden content authority, notification audit guarantee or arbitrary editor/shell |
| [Host diagnostics, services and logs](host-diagnostics-services-logs.md) | Process/pressure/limit evidence, exact service relations, identity/session reads and bounded structured logs | No fictional generic launchd control, compulsory historical-metrics daemon or zero-for-unknown fields |
| [Storage topology and operations](storage-topology-operations.md) | Drives, logical layers, mounts, encryption, RAID/LVM, health, snapshots and native storage jobs | Paths are not device identities; destructive targets and recovery need native proof |
| [Network diagnostics and policy](network-diagnostics-policy.md) | Interfaces/routes/resolvers/sockets/firewall and explicit bounded diagnostics/protected changes | Runtime differs from persistent state; connection loss does not prove rollback |
| [Workloads, images and backups](workloads-images-backups.md) | Detected VM/container/image/immutable-host providers and structured data-backup/restore jobs | No implicit manager activation; guest/rootless scopes, credentials and restore outcomes remain explicit |
| [Identity and application configuration](identity-application-configuration.md) | Account/group/auth/schedule administration and reviewed daemon configuration/validation adapters | No root editor, arbitrary hooks, password-hash inventory or universal parser/plugin engine |
| [Package security and SBOM](package-security-sbom.md) | Software evidence, SDK standards adapters, optional isolated scanners and trustworthy advisory assessment | Unsupported/stale coverage is not clean; central databases and feed retention stay outside transient Broker |
| [Agent jobs and evidence](agent-jobs-evidence.md) | Typed operation lifecycle, approval/authority bindings, receipts, evidence queries/relations and SDK reconstruction | Durable fleet state and general command authority remain separate; indeterminate outcomes stay truthful |

A domain plan owns native payload semantics. The operation plan supplies common admission, identity, authority and observation rules; it must not become a generic method/argv dispatcher. Cross-links route overlapping source features rather than promising every reference module becomes a built-in provider.

## Dependencies are effect-specific

```mermaid
flowchart TD
    R[Existing typed native evidence] --> P[Package ownership and catalogues]
    R --> F[Filesystem watch reconciliation]
    R --> D[Logs and richer diagnostics]
    R --> I[Infrastructure provider reads]
    P --> S[SDK SBOM and explicit assessment]
    J[Operation authority and receipts] --> T[Package changes]
    P --> T
    J --> W[Conditional file edits]
    F --> W
    W --> C[Validated application configuration]
    D --> C
    J --> C
    I --> A[Storage network workload actions]
    J --> A
```

Read-only workstreams can proceed independently. A watch does not need write permission; importing an SBOM does not need host execution; browsing packages does not need repository refresh. Mutations require their own native planner, target validation, permission, lock, lifetime and verification contract even when they share an operation envelope.

## Decisions retained across every plan

- **Identity before action:** host/boot/manager/provider/root/object lifetime and observed revision are different fields. Display names never grant authority.
- **Evidence before conclusions:** record source, scope, coverage, sample/clock interval, continuity and uncertainty. Correlation needs an evidence edge, not a matching string.
- **Native semantics before portability slogans:** capability gates preserve provider differences, native version comparison, formats, cancellation and recovery limits.
- **Explicit effects:** planning can consume CPU, read secrets or run validators. Network refresh, code execution, privileged helpers and service activation are never hidden reads.
- **Bounded ownership:** limit native buffers/threads/handles as well as wire bytes, queues, caches, history, staging, jobs and output. An uncancellable native call retains its resource owner.
- **Truthful outcomes:** submission, completion, cancellation request, observed cancellation, partial effects and verification are separate. A lost connection cannot become success or failure by guesswork.
- **No frontend collectors:** Console and IDE render typed SDK state, compact freshness/coverage and contextual actions. They do not parse native commands independently.
- **No silent durable daemon:** provider-owned operations or an explicitly installed durable owner may outlive Broker. Fleet retention, scheduling and central approvals remain application/orchestrator concerns.

## Implementation acceptance

Each accepted code slice must migrate generated contracts and all SDK consumers together, retain explicit negotiation/backward-compatibility decisions and pass the golden Go lint/format baseline plus pinned protobuf formatting/lint/generation checks. No new lint waiver substitutes for choosing a proper resource owner.

Prove consumer-visible behavior with deterministic regressions for uncertain edges and actual supported-platform scenarios. Include denial, stale targets, native contention, cancellation/disconnect, partial and indeterminate effects, hostile metadata and resource pressure. Measure representative process counts, large directories, package databases, log rates and concurrent clients; synthetic fixture comparisons are not native speedup or frontend FPS claims.

Provider-specific actions remain unavailable until those gates pass. Documentation is not implementation, a reference screenshot is not native proof, and an operation receipt is not proof that the intended remediation worked.
