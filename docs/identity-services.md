# Identity and services

These probes are read-only. They do not invoke account tools, service tools, shells, NSS name resolution, LDAP, or Active Directory searches. They never read a shadow database or collect service environment variables. Account and service metadata may still be sensitive and remains subject to broker authorization.

## Registration and common runtime behavior

`identity.New()` returns `[]extension.Probe` containing `identity.users`, `identity.groups`, and `identity.current`. The probes share one local-directory cache. `services.New()` returns the single `extension.Probe` named `services`.

The probes advertise LIST, GET, and WATCH. Collection returns an immutable typed snapshot; the runtime owns ID lookup, filters, pagination, shared polling, and watch diffs. Request page sizes do not change a native scan. Records and metadata slices are newly allocated for each collection, even when directory data comes from cache. There is no identity or service action surface.

## Identity records

`identity.users` uses the native user ID as record ID. `user_id` identifies the account, `group_id` identifies its known primary group, and `member_ids` contains known direct local group IDs, including the primary group when available. Display names and home paths are returned only when the native local account source provides them.

`identity.groups` uses the native group ID as record ID. A group record sets `group=true`; its `member_ids` contains known direct user IDs and locally known primary-group members. IDs prefixed with `name:` preserve an unresolved local member name. macOS can also return unresolved `uuid:` member references and `group-uuid:` nested-group references. These unresolved or unexpanded relationships make the snapshot partial. References are never discarded merely because a local account cannot resolve them.

`identity.current` always returns two records:

- `current` contains the broker's real process user and primary group IDs.
- `effective` contains its effective user and primary group IDs.

Both records set `current=true` and `effective_user_id`. Separate records preserve the effective group without overloading the schema's real `group_id`. Their `member_ids` contains native supplementary or enabled token group IDs, not an enterprise group search. Names are optional enrichment from an already-populated, unexpired local-directory cache. A current-identity request never initiates an account enumeration. Empty names do not invalidate native numeric IDs or SIDs. These records describe the broker process, not all login sessions or the SSH client's local identity.

### Linux

Local accounts come from structured `/etc/passwd` and `/etc/group` records, opened read-only and nonblocking, then checked to be regular files. The parser selects account IDs, names, primary groups, display names, homes, and member names. It does not retain password fields or read `/etc/shadow` or `/etc/gshadow`. NIS compatibility directives are reported and skipped rather than resolved. Duplicate native IDs and malformed records are reported as partial; the first valid record for each ID remains authoritative within the snapshot.

Current IDs and supplementary groups come directly from process credential system calls. No `os/user`, `getent`, `id`, or NSS lookup occurs. Account enumeration is local-file visibility only, including inside containers and mount namespaces. It does not describe every account known to configured NSS providers.

### macOS

macOS builds use the public OpenDirectory and CoreFoundation frameworks through the pinned purego bindings. This includes `CGO_ENABLED=0` release artifacts for both Darwin architectures; account enumeration does not require a target C toolchain. Queries target `/Local/Default`, not a search node or an enterprise directory. They request only account and direct membership attributes. Signed directory IDs are normalized to the unsigned native UID/GID representation. UUID member references are joined to locally enumerated users where possible. Nested groups remain explicit references rather than being falsely presented as fully expanded membership.

An asynchronous OpenDirectory query is scheduled on the collecting thread's run loop. The collector pumps that loop in 20-millisecond slices, checks context cancellation, unschedules the query, clears its callback, and releases owned native objects before returning. It does not start a Go lookup goroutine. All probe instances share a native-query gate, and one process-lifetime callback bridge receives integer tokens rather than pointers to Go state. Retired tokens reject late callbacks. Framework initialization and cached attribute conversion still involve synchronous native calls; Go cannot forcibly interrupt a native system call in progress.

The frameworks and native function bindings load once per process. Only the fixed library handles and one callback bridge remain resident; account queries, nodes, attribute arrays, errors, and copied detail objects have explicit ownership and cleanup. Source or binding failure produces a structured native error, not a cgo-only fallback or a misleading `/etc/passwd` substitute. UTF-8 conversion verifies the original UTF-16 length so malformed or embedded-NUL attribute values cannot be silently truncated.

### Windows

Local users come from `NetUserEnum` and `NetUserGetInfo` level 4. User IDs are SIDs. Native primary-group RIDs are combined with each native user SID's account-domain prefix to obtain primary-group SIDs without a domain search. Only selected metadata is retained; the native password pointer is never read. Local aliases and their direct SID members come from `NetLocalGroupEnum` and `NetLocalGroupGetMembers` level 0. Every enumeration selects the local computer with a null server parameter. Native buffers are freed on all return paths, and pointers, lengths, UTF-16, strings, and SID extents are checked before conversion.

Group `group_id` and record IDs are native SIDs. Since local-alias enumeration supplies names, bounded `LookupAccountName` calls qualify those names with `BUILTIN` or the local computer's account domain and explicitly select that computer. Results outside the requested local account domain are rejected. There is no member SID-to-name or arbitrary domain lookup. Primary-group SIDs can refer to native groups outside the local-alias enumeration; direct alias enumeration is not a transitive enterprise membership graph.

Current identity reads the process token and the current thread's effective token while keeping collection on one OS thread. IDs remain native SIDs. Group lists contain enabled, non-deny-only groups and exclude integrity and logon SIDs; they are not a complete authorization decision. Token reads have a one-MiB buffer cap and at most three size-negotiation attempts. Local NetAPI calls are synchronous and cannot be forcibly cancelled by a Go context. Cancellation is checked between calls and pages, and no timeout wrapper leaves a blocked lookup goroutine behind.

### Identity limits and errors

Local scans share a context-aware single-flight gate and a 15-second cache. Each collection has a three-second context budget. Current credentials bypass directory enumeration and never wait behind its gate. Failed native loads are not cached as successful data; source-specific failures remain visible through structured protocol status or partial metadata.

A scan accepts at most 65,536 account records, 16 MiB per local source, and 64 KiB per Linux structured line. Native arrays and individual account fields have additional bounds. Membership is capped at 4,096 references per record and 262,144 direct references per source. Truncation, malformed input, unresolved members, unavailable joins, and native failures set partial metadata or produce a structured error. Synchronous local filesystem and platform API calls can outlast cancellation while inside the OS; no implementation claims a hard wall-clock bound on an uninterruptible kernel call.

## Services

`Service.scope` (field 10) qualifies `name` within `manager`: Linux systemd uses `system`, Windows SCM uses `local`, and Darwin launchd uses `system` or `user/<uid>`. Preserve this typed scope rather than deriving it from a display label or PID. A PID is an observed process association, not a stable process identity or proof of control authority. An absent scope from an older peer remains unknown.

### Linux systemd

Linux service collection uses `github.com/godbus/dbus/v5` against `/run/dbus/system_bus_socket`. It does not honor environment-selected D-Bus addresses, autolaunch a bus, activate systemd, or execute `systemctl`. Authentication uses the effective Unix identity. Every private connection is closed when collection ends, including on cancellation or authentication failure.

`org.freedesktop.systemd1.Manager.ListUnits` supplies unit name, description, load state, active state, substate, and object path. Only loaded `.service` units are returned. This includes loaded inactive and transient services, but not every installed inactive unit file or per-user service manager. Each record ID is its unit name, and `manager` is exactly `systemd`.

Named `Properties.Get` calls retrieve `Service.MainPID`, `Unit.Requires`, and `Unit.Wants`. The collector deliberately does not use `GetAll(Service)`, which would also read sensitive service configuration. Relationships may name targets, sockets, and other unit types; they are direct relationships, not a transitive graph. Names are sorted and deduplicated without mutating native reply storage.

A service can disappear or change state between the list and property reads. Property denial, disappearance, native errors, or timeout makes the snapshot partial. Because the current service schema has no per-property presence bits, a zero `main_pid` or empty relationship list in a partial snapshot is not proof that the native value is zero or empty. Limitations explicitly report unavailable properties. The snapshot is not an atomic manager transaction.

Linux services have one concurrent collection, four property workers, a five-second collection context, a 300-millisecond per-property deadline, and a 65,536-unit native scan cap. The D-Bus transport validates fixed frame headers before the library can allocate a declared body. Frames are capped at eight MiB, collection reads at 32 MiB, writes at eight MiB, and authentication input at 64 KiB. Relationships are capped at 4,096 per property and 262,144 retained names per collection. Reaching a bound returns RESOURCE_EXHAUSTED or explicit partial metadata; it never silently claims a complete service view.

System-bus denial returns PERMISSION_DENIED. An absent or refused system-bus socket, or an unowned systemd bus name, returns UNSUPPORTED with a reason. Vanished units return RESOURCE_GONE internally and preserve the enumerated unit state with partial metadata. Unsupported operating systems return UNSUPPORTED; Darwin has the separate limited launchd observer below, not a systemd substitute.

The `services` WATCH uses runtime polling and snapshot diffs. It reports sampled state changes, not every intermediate transition. Structured log ingestion is not exposed by these probes, and service descriptions are not log records.

#### Native unit inventory

Use `service-units` for loaded canonical `.service` and `.timer` units in the Linux system manager. `LIST` returns bounded pages of `ServiceUnit` summaries. `GET` reads one exact `Record.id` and adds selected details. Unit names are manager- and scope-qualified; `manager_generation` distinguishes bus and manager ownership. This observation does not grant control. The separate [service-control API](service-control.md) requires fresh inspection and explicit grants.

A service's selected details can identify `oneshot` and report an observed main PID and exit result. Timer details include activation targets and available next and last trigger evidence. A monotonic schedule can include a Unix-time estimate at observation; it is not a native calendar deadline. Missing properties remain unknown. The inventory does not enumerate unloaded unit files, aliases, per-user managers, or other unit kinds.

`WATCH` subscribes before listing. Install the complete cut at `SNAPSHOT_END`, then apply native `CREATE`, `UPDATE`, and `DELETE` batches. Changes can invalidate selected details without changing a row's coarse state. The stream converges on native state; it does not promise every intermediate transition or durable replay. Each attachment gets a new source generation. On `DATA_GAP` or `RESYNC_REQUIRED`, discard continuity and open a fresh watch without a resume token. No polling is used to repair a gap.

### macOS launchd

Darwin collection calls public `SMCopyAllJobDictionaries` through purego and CoreFoundation. It uses no private XPC, shell, `launchctl`, elevation, or service controls. `manager` is `launchd`; record IDs are `<scope>/<label>`. The system bootstrap context is scoped `system`; the caller-UID context is scoped `user/<uid>`. The latter does not establish GUI/login-domain coverage, and the collector never infers `gui/<uid>`.

This public API has been deprecated since macOS 10.10, and its returned dictionary fields are not stable across macOS releases. Coverage excludes exhaustive inspection of other users, GUI/login contexts, XPC services, and configured but unloaded plist files. Successful collections remain partial with `enumeration_complete=false`; polling reports sampled loaded jobs, not every transition.

Only a valid positive native PID sets `active_state=running` and `main_pid`. Missing or zero PID leaves activity `unknown`, not stopped. A valid native `last_exit_status` is historical wait status, not current failure. Public launchd observations do not identify the exit time or a matching unified-log subsystem. Dependencies are unavailable. A NULL native result does not distinguish denied access from unavailable scope or another error; if no domain yields a usable array, collection returns DATA_GAP.

Conversion accepts at most 4,096 jobs across both contexts, 1,024 UTF-8 bytes per label, and 4 MiB of retained labels. CoreFoundation allocates each full native array before these conversion bounds apply. Owned arrays, created keys, and library handles are released after collection. Neither the five-second caller context nor cancellation can preempt an in-progress native call. One native worker per persistent probe remains admitted until native cleanup finishes, even if the caller has already returned; repeated timeouts cannot admit additional workers on that probe.

### Windows Service Control Manager

Windows collection opens the local Service Control Manager with only `SC_MANAGER_CONNECT` and `SC_MANAGER_ENUMERATE_SERVICE`. It pages `EnumServicesStatusEx` for Win32 services, excluding drivers, and returns native service names, display labels, states, and valid process IDs. `manager` is exactly `scm` and `scope` is `local`; `load_state` is `registered`, not an assertion that the executable is loaded. `description` contains the native SCM display name.

Services are opened with `SERVICE_QUERY_STATUS` and `SERVICE_QUERY_CONFIG`, or status-only access when configuration is denied. The safe query and cleanup methods in `windows/svc/mgr` operate on these read-only handles. The collector does not use `mgr.Connect` or `mgr.OpenService`, which request all-access handles, or unbounded list/configuration helpers. It never starts, stops, installs, changes, or deletes services.

`QueryServiceConfig` supplies direct dependencies through a bounded native MULTI_SZ. `requires` preserves service names; `group:` references identify native load-order groups. `wants` has no SCM equivalent. Pending and stopped states do not expose an invalid native PID as an authoritative process association. Service disappearance, configuration denial, malformed native data, and resource limits are structured errors or explicit partial visibility. The SCM itself may omit services for which the caller lacks status-query access.

SCM enumeration uses 256-KiB pages, at most 65,536 records, and a 16-MiB retained text budget. Configuration reads use fixed eight-KiB buffers. Direct relationship counts share the 4,096-per-record and 262,144-per-collection caps. Collection uses the common five-second context and checks cancellation between synchronous local API calls; an in-progress native SCM call cannot be forcibly interrupted by Go. No timeout wrapper or background lookup goroutine survives a cancelled request. WATCH remains runtime polling, not a claim of lossless native event delivery.

## Validation

Deterministic tests cover structured account parsing, canonical IDs, malformed and duplicate input, file/line/record/membership limits, membership joins, immutable output, cache sharing and cancellation, native-error mapping, current Unix credentials, signed macOS IDs, cgo-free CoreFoundation ABI round trips, native string bounds, retired callback tokens, bounded Windows string/SID conversion, native primary-group SID conversion, service property conversion, D-Bus signatures, frame fragmentation, frame/authentication byte limits, SCM state/PID validity, native page layouts, bounded MULTI_SZ conversion, and invalid UTF-16. Fuzz targets exercise account parsers, relationship conversion, guarded D-Bus headers, and SCM dependency lists. Benchmarks cover account parsing, cached identity snapshots, relationship conversion, and frame guarding.

The optional Linux integration test runs with `SYSTEMS_BROKER_SYSTEMD_INTEGRATION=1` on a host exposing systemd's system-bus API. It requires real loaded services and validates typed unit records and canonical relationships. `SYSTEMS_BROKER_WINDOWS_SERVICE_INTEGRATION=1` enables real native SCM enumeration and requires a running user-mode service PID. `SYSTEMS_BROKER_IDENTITY_INTEGRATION=1` enables native local-directory and current-identity checks. Normal unit tests do not silently substitute a fake service manager when a native manager is absent.

Cross-compilation alone does not establish support. The newer Darwin arm64 working tree has a real local launchd smoke observation: 1,033 jobs, comprising 465 system jobs and 568 `user/501` jobs, with 574 positive PIDs. This establishes that fixture's public native enumeration, not exhaustive visibility, GUI-domain identity, controls, other Darwin architectures, or a new hosted-CI matrix. See [platform support](platform-support.md) for the separate historical `v0.1.0` acceptance and Windows native evidence. macOS account enumeration uses public system frameworks in both cgo and non-cgo artifacts; native platform behavior still requires platform-specific validation.
