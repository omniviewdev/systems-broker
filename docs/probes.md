# Probes and runtime

A compiled-in probe implements `pkg/extension.Probe`: descriptor, capability reporting, and context-bounded immutable typed snapshots. Register probes with `internal/runtime.New`. Transport routing needs no probe-specific changes. `ActionProbe` and `EventProbe` isolate mutation and native event ownership. Dynamic Go plugins are not used.

| Identifier | Native source | Delivery |
|---|---|---|
| processes | Linux procfs; native Darwin/Windows process APIs | Shared polling snapshots and full-record deltas |
| host.metrics | Native CPU, memory, kernel and boot APIs | Shared polling |
| host.filesystems | Native mount and filesystem statistics | Shared polling |
| host.disks | Native disk counters | Shared polling |
| host.zfs | Linux OpenZFS kstats: cache and the state of each imported pool | Shared polling; a pool's record ID changes when it is recreated |
| host.sensors | Linux hwmon temperature, fan, voltage, power and current channels | Shared polling; one bounded worker per chip, drivetemp values never read |
| network.interfaces | Native interfaces, addresses and counters | Shared polling |
| network.routes / network.neighbors | Linux route netlink; explicit unsupported capabilities elsewhere | Shared polling |
| network.sockets | Linux SOCK_DIAG; native platform socket APIs | Shared polling |
| resource-groups | Linux cgroup v2 files below explicit roots of the hierarchy at `/sys/fs/cgroup` | Shared polling; deletion and creation when a group is replaced |
| identity.users / identity.groups / identity.current | Local accounts and effective credentials | Bounded snapshots |
| services | Linux systemd D-Bus | Shared polling reconciliation |
| packages | Native dpkg/APK installed databases; Darwin Homebrew receipts and installed cask metadata | Bounded inventory snapshots and polling; no provider execution or network work |
| packages.providers | Bounded installed-database headers and Homebrew prefix discovery | Provider-instance, readability, field-support and format evidence; no installed-entry scan |
| capabilities | Dynamic native capability inventory | Shared polling |
| diagnostics | Broker runtime and collection counters | On demand or polling |
| process.lifecycle / network.lifecycle | Explicitly enabled optional Linux eBPF | Shared native events |

Descriptors and capabilities determine actual host availability. This inventory is not a runtime validation claim. Environment variables and logs are not collected. Process enrichment requires explicit fields: `executable`, `arguments`, `read_bytes`, `write_bytes`, `cgroup`, `cpu_cores`. Typed process actions require `--allow-process-control`, the complete stable identity, and native permission.

## Resource groups

`resource-groups` reads Linux cgroup v2 groups without a process or service selector. Every LIST and WATCH needs `filter.resource_groups`: one to sixteen distinct roots relative to the cgroup2 mount at `/sys/fs/cgroup` (`"."` is the mounted root, for example `system.slice`, `qemu.slice` or `lxc`), a descendant `depth` from 0 to 32, and `max_groups` from 1 to 4096. Roots never contain empty, `.` or `..` components and are opened with `openat2` without symlinks, magic links or mount crossings. The runtime rejects this selection on every other probe. Request fields project sections: `cpu`, `memory`, `memory.stat`, `memory.events`, `swap`, `pids`, `io` and `pressure`. Without fields a group carries identity and `cgroup.events` state only. Capability declarations are `cgroup.groups`, `cgroup.io` and `cgroup.pressure`.

The broker never writes a cgroup file, never resets `memory.peak`, and reads no cgroup v1 counters. A hybrid or v1-only layout, a cgroup2 mount that is a subtree, or no cgroup2 mount at `/sys/fs/cgroup` returns `UNSUPPORTED` and an `UNSUPPORTED_KERNEL` capability with a fixed reason for each layout. `brokerctl cgroups list|watch --root PATH --depth N --max-groups N --fields ...` prints one row per group; unavailable values print their status, never zero. Units, states and identity are in [the metrics contract](metrics.md#linux-resource-groups).

## Separate package-management domain

`packages.management` is a revision-1 unary domain using `OPERATION_PACKAGE_MANAGEMENT`, not an inventory `EXECUTE`, `ActionProbe`, watch, or history stream. Its typed results never enter telemetry retention. Installed package IDs and provider joins do not grant its roles.

Public Homebrew formula/cask catalogs require independent, default-off `packagecontrol.Policy.AllowCatalogue` authority. Only explicit refresh performs fixed-origin HTTPS work; search and paging read bounded cached generations. No installed inventory is uploaded, and a public version is neither native update advice nor installability proof.

Native queries and exact formula upgrades require an operator-started `package-owner`, an explicit `OwnerSocket`, separate `AllowQueries`/`AllowUpgrades` grants, and intersected owner policy. Normal Broker startup starts no package executor, listener, or service. Local mode and existing inventory/filesystem/service grants do not imply package roles.

Only the reviewed Darwin Homebrew control profile can execute; unknown profiles stay inspection-only even with matching digests. Formula approval covers the native current-policy effect envelope, not a frozen changeset or sandbox. Casks remain information-only; dpkg/APK remain offline inventory providers. See the [package-management contract](package-management.md), [native public-catalog evidence](evidence/package-catalogue-native.json), and [acceptance ledger](implementation-progress.md). Catalog evidence does not establish native upgrade or recovery acceptance.

## Default limits

Ordinary snapshot pages default to 256 records, with a 4096 maximum; individual domains can impose tighter limits. Native snapshots cap at 65536 records and 8 MiB each. Combined retained snapshots cap at 32 MiB. The runtime allows 16 compatible collector groups, 32 subscriptions, and four concurrent polling workers. One 25 ms scheduler coordinates collection; no ticker runs per subscriber. Requested sampling intervals range from 250 ms to 60 seconds. Collection deadlines default to five seconds. Package-management catalog, query, and durable-worker budgets are separate; native writes do not inherit the collection timeout.

Each group retains at most 1024 journal batches, 512 KiB, and 60 seconds. Queries share work only with equal probe, fields, and selectors. Subscriber queues are bounded. Overflow ends delivery with explicit gap or resynchronization status. Subscriber intervals govern delivery from the shared source journal. Full-record updates favor simple reconstruction; measured costs belong in performance documentation.

Process and socket IDs include native lifetime tokens; package IDs retain provider-specific database/prefix scope. Snapshot markers and chunks share one baseline sequence. Subsequent journal batches increment sequence by one. A new broker instance never claims continuity with an old instance. Incomplete native scans retain unseen previous records with explicit partial metadata, rather than inventing exits.

A new probe must document units, identity, coverage, sensitive fields, native resource bounds, cancellation limits, and loss semantics. It must close owned handles and never turn permission failures into fabricated empty success.
