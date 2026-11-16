# Package browsing and managed Homebrew updates

Package management is separate from installed inventory. The [delivery ledger](implementation-progress.md) and native evidence determine acceptance; an API or an approval screen alone does not prove a native update worked.

## Three independent surfaces

| Surface | Source | Effects |
| --- | --- | --- |
| Installed inventory | Bounded dpkg/APK/Homebrew installed evidence | No provider execution, network refresh or package writes |
| Available software | Explicit official Homebrew formula/cask HTTPS refresh; cached pages and search | Public metadata download into bounded Broker memory; no installed inventory upload |
| Native updates and operations | Explicitly enrolled Homebrew and separately started durable owner | Trusted provider code, cache/network activity and, after approval, native formula upgrade effects |

A public version is not an installation, native candidate, solver result or installability guarantee. Native outdated evidence supplies update candidates; the SDK never substitutes lexical or semantic-version ordering. Casks remain information-only. APT/APK execution is unsupported without its separately accepted native adapter.

```mermaid
flowchart LR
    UI[Console / IDE / agent] --> SDK[Go SDK]
    SDK --> B[Transient Broker]
    B -->|explicit public refresh| C[Official catalog / bounded cache]
    B -->|authenticated local IPC| O[Explicit package owner]
    O --> W[Typed operation worker]
    W --> H[Reviewed Homebrew interface]
    O --> L[Fsynced intent and receipts]
    W --> L
```

## Explicit authority

`pkg/packagecontrol.Policy` contains independent default-off `AllowCatalogue`, `AllowQueries` and `AllowUpgrades` roles and an operator-configured `OwnerSocket`. Queries require an owner; upgrades require queries and an owner. A socket alone grants no provider execution. Broker policy intersects the owner's native prefix/query/upgrade policy.

Neither `--local`, SSH login, filesystem grants, inventory access nor frontend confirmation grants package changes. Normal Broker startup has no listener and never installs or starts an owner. The same artifact exposes the explicit `package-owner` mode.

The Console exposes `--package-catalogue`, `--package-owner`, `--package-queries` and `--package-upgrades` for explicit local launch policy, plus saved-profile settings. The corresponding flags do not install a service or grant authority to a missing owner.

## Owner setup and native compatibility

Start an owner deliberately, as the same non-root account that runs Homebrew. Supply a private state directory under an existing `0700` parent and a short Unix socket path under a separate private `0700` directory. The socket must stay outside the durable store. Workers need additional socket-name space; long paths fail before execution.

```sh
systems-broker package-owner inspect \
  --state-dir /private/operator-state/package-owner/store \
  --homebrew-prefix /opt/homebrew

systems-broker package-owner serve \
  --state-dir /private/operator-state/package-owner/store \
  --socket /private/operator-run/package-owner.sock \
  --homebrew-prefix /opt/homebrew \
  --allow-queries \
  --allow-formula-upgrades
```

These paths are operator examples, not directories the application creates automatically. `inspect` fingerprints code/configuration without executing Homebrew or enrolling a prefix. `--expected-code-digest` immediately follows its `--homebrew-prefix` when an explicit identity assertion is required.

Execution requires a reviewed native control profile independently of matching digests. The initial reviewed core is Homebrew commit `1cd7b3e1341b257955f5d31106637d7696019129`: 3,364 core files/links, content fingerprint `2943bbb20fc80c80fdc3162465438618b6e0abe7cb26fbc83f8a6c2c831fe590`. Full enrollment additionally binds loaded Library/vendor Ruby/taps, native objects, effective configuration and execution policy. A digest is neither a signature nor support for an unknown interface. Receipt `homebrew_version` is historical, not the current engine release.

Unknown or modified control profiles remain inspection-only. Do not downgrade a production package manager merely to satisfy a fingerprint. Inventory and public catalogs remain useful while a newer profile awaits review and native acceptance. Existing receipts must remain accessible even when current native enrollment fails.

Inspection remains execution-free, including Git helpers. The CLI reports whether a configuration requires modern Git separately from whether selected-Git evidence has been validated. A native query grant permits enrollment/revalidation to run only fixed, bounded developer-directory, Git-version and selection-key probes before Homebrew execution. Their selected executable, contents, kernel identity, version and semantic selection evidence bind the execution identity; a cold-to-warm cache with the same meaning is not identity drift.

Git trust is explicit operator policy. Both `package-owner inspect` and `package-owner serve` accept `--git-trust-policy`, defaulting to `strict-v1`. Unknown or misspelled policy names fail before native helpers run; native requests and workers cannot override the enrolled value. Inspection reports the configured policy while Git capability remains unknown and never runs a helper.

`strict-v1` preserves the strict ownership and non-writable-code rules. An operator may explicitly choose `--git-trust-policy darwin-admin-git-v1` to trust the built-in macOS administrator principal, GID `80`, for eligible root-owned ancestor directories of active-developer Git and the fixed Git-probe helpers only. This does not trust arbitrary groups or infer approval from current group membership. It does not permit writable final executables, other-writable or set-ID ancestors, administrator-owned replacements, or broader authority for brewed Git, `tool.sh`, Homebrew/Ruby/tap code, or private execution directories. Descriptor-acquired ACL evidence rejects mutation grants to untrusted principals and binds accepted authority into enrollment.

Native code authority includes root and the current UID under either policy. The opted-in policy additionally trusts macOS administrators on those eligible ancestors: they can influence executed native code without becoming root. **Do not opt in if macOS administrators are adversarial.** This is a trust decision, not a privilege grant, signature assertion, sandbox, or atomic barrier against trusted writers. Fixed arguments, private HOME, `NO_SUDO`, descriptor checks, and repeated revalidation do not contain malicious trusted code or prevent all namespace races. Selecting a policy never changes host permissions, configuration, or upstream Git selection.

Configured policy remains bound even when brewed Git wins selection. Policy, every program's proof authority, and the selected executable's authority digest bind the selection identity, owner policy revision, execution context, and complete proposal effect disclosure. A policy or authority change invalidates prior enrollment and unadmitted proposals; equivalent cold/warm native-cache semantics do not.

[Native Git authority acceptance](evidence/native-git-authority.json) records the compatibility failure, regression gates, bounded security review, and explicit fixture-only trust authorization. It is separate from native package-update acceptance.

Homebrew-generated `core.fsmonitor=false` requires the actual selected Git to understand boolean monitor settings. Git through 2.35.1 can instead treat `false` as a hook pathname; the native profile therefore requires Git 2.36 or later for that configuration, rather than blindly allowing the text or silently choosing a different Git. Active, arbitrary-path and ambiguous monitor configuration stays unsupported. These checks do not establish a helper signature or sandbox. See [Git's filesystem-monitor compatibility warning](https://git-scm.com/docs/git-config#Documentation/git-config.txt-corefsmonitor).

## What approval means

The user explicitly selected the **native current-policy effect envelope**, rather than the earlier strict complete-changeset requirement. This is a scoped product decision, not a claim that Homebrew gained a frozen solver plan or atomic commit fence.

A proposal binds an exact native formula, observed installed/current versions, provider/code/configuration/definition/trust evidence, policy, authenticated owner scope, expiry and all effect disclosures. It supplies an owner-issued authenticated attempt token and an exact confirmation phrase. Submission requires full review and that phrase. Enter alone does not approve.

The envelope discloses provider code, possible source builds, dependency/dependent repair, scripts, cache/network activity, external races and incomplete containment. Fixed argv, non-root identity, no controlling terminal, explicit policy and owned supervision are enforced boundaries. `NO_AUTO_UPDATE`, `NO_INSTALL_CLEANUP`, `NO_ANALYTICS` and `NO_SUDO` are provider controls, not a sandbox. Missing API metadata or Portable Ruby can still cause downloads. Trusted scripts can have effects that these settings do not contain; no universal privilege, endpoint or filesystem containment is claimed.

Pins, HEAD, aliases/renames, unknown selection proof, implicit trust additions, cask apply, arbitrary flags, force/overwrite, dependency bypass, provider self-update, cleanup and recovery are not enabled. Qualified targets require already-present exact item trust; a tap-level trust entry is insufficient. No package name from a catalog becomes action authority.

## Durable lifecycle and uncertainty

The explicit owner enrolls a fixed prefix coordination anchor, a permanent advisory fence and a durable active-operation barrier. The anchor prevents another cooperating owner state directory from creating an independent write lane. Native Homebrew locks remain separate; external administrators and arbitrary scripts are not fenced atomically.

Admission reserves finite capacity and records intent before launch. A typed worker receives private bootstrap/fence descriptors, survives listener/Broker/client disconnect, and owns native wait, independent output drainage and settlement. Native submission intent is durable before the fork ambiguity edge. A returned PID alone is not recovery authority.

Listener restart authenticates existing workers and reads durable receipts; it never recreates an applying worker. Interrupted registry transactions recover typed stored transitions, never native effects. Lost worker continuity or irrecoverable storage leaves an indeterminate operation and retained barrier. Storage-quarantined receipts preserve only authenticated known bindings; missing target/code evidence stays unknown.

A failed continuity probe may update a receipt only if its observed durable sequence and worker binding still match; newer original-worker progress remains intact. Unchanged failure observations do not rewrite receipts. Private startup status uses a fixed, versioned stage/cause message, not raw stderr. Receipts retain the first actionable startup diagnostic without treating it as proof of non-submission, settlement, or safe replay.

[The first native acceptance failure](evidence/package-owner-native-preflight-failure.json) records an uncertain admission with its barrier preserved. A later isolated test case cannot resolve that admission. Missing native-start evidence, worker exit, or a diagnosed startup bug does not authorize deleting its state or retrying its intent.

[Independent native SDK acceptance](evidence/package-owner-native.json) records a real formula update across immediate initiating-client closure and listener restart. The same worker and native upgrade remained alive during the listener gap; authenticated recovery returned successful native exit, complete drainage and independent requested-target verification. A duplicate original request returned the same settled job rather than starting another update. Retained older kegs and continuing-effect uncertainty remain explicit.

[Actual Console acceptance](https://github.com/omniviewdev/systems-console/blob/main/docs/evidence/package-managed-native.json) separately covers native query and full effect review at 120×40 and 80×24, then one exact typed update to 3.0.0. The real interface displayed APPLYING and retained the complete before/after version sets, native exit, target verification, diagnostic loss, cleared barrier and continuing-effect uncertainty.

[Independent completion and cleanup](evidence/package-native-cleanup.json) records endpoint-only SDK verification, the genuine linked 3.0.0 binary and empty native outdated list. Exact owned listeners and Console processes stopped; the successful fixture was privately archived before removal. The earlier uncertain prefix/store/barrier and forensic artifacts remain preserved, not silently cleared.

Stopping the listener ends admission and observations, not an applying update. Cancellation is unsupported after native submission. Deadlines and disconnect do not kill package writers. There is no automatic retry or rollback. An ambiguous submission is recovered by read-only job/key lookup, not another submit.

Receipts separate submission certainty, native exit, output drainage/truncation, requested-target verification and continuing-effect uncertainty. Successful exit is not verification or application health. Native wait plus real pipe EOF can settle a command despite diagnostic truncation; descendants holding pipes retain worker ownership. Neither EOF nor verification proves every script effect ceased.

## Bounds and performance

Catalog refreshes use fixed official aggregate URLs, no environment proxies/credentials or cross-origin redirects. Hashing covers decoded source bytes; HTTPS-origin verification is not signature verification. Promotion is atomic; failure preserves stale prior evidence. Search/page reads never start network work. Generation/query/session/authority-bound continuations fail explicitly after replacement.

Each source admits at most 65,536 entries, 96 MiB decoded input and 16 MiB conservatively charged projection. Formula/cask current plus staging projections cap at 64 MiB. Pages default to 50, max 128, with a 512 KiB ceiling reduced for transport. Queries cap at 256 UTF-8 bytes and eight terms.

The owner bounds connections, active handlers, native workers, pending proposals, retained receipts and diagnostics independently. Output keeps draining/discarding after retention pressure rather than blocking a native writer. Ambiguous workers and barriers remain charged. These bounds do not promise finite runtime or containment for arbitrary trusted native code.

[Component profiling](evidence/package-catalogue-native.json) and [real child-Broker/SDK acceptance](evidence/package-catalogue-wire-native.json) record separate observed public-catalogue generations. Neither proves native update execution or installability.

## Native references

- [Homebrew structured queries](https://docs.brew.sh/Querying-Brew)
- [Official public API](https://formulae.brew.sh/docs/api/)
- [Installed inventory semantics](https://docs.brew.sh/Homebrew-Inventory-and-SBOM)
- [Environment controls](https://docs.brew.sh/Manpage#environment)
- [Pinned upgrade implementation](https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/upgrade.rb)
- [Pinned environment bootstrap](https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/bin/brew)
