# Probes and runtime

A compiled-in probe implements `pkg/extension.Probe`: descriptor, capability reporting, and context-bounded immutable typed snapshots. Register probes with `internal/runtime.New`. Transport routing needs no probe-specific changes. `ActionProbe` and `EventProbe` isolate mutation and native event ownership. Dynamic Go plugins are not used.

| Identifier | Native source | Delivery |
|---|---|---|
| processes | Linux procfs; native Darwin/Windows process APIs | Shared polling snapshots and full-record deltas |
| host.metrics | Native CPU, memory, kernel and boot APIs | Shared polling |
| host.filesystems | Native mount and filesystem statistics | Shared polling |
| host.disks | Native disk counters | Shared polling |
| network.interfaces | Native interfaces, addresses and counters | Shared polling |
| network.routes / network.neighbors | Linux route netlink; explicit unsupported capabilities elsewhere | Shared polling |
| network.sockets | Linux SOCK_DIAG; native platform socket APIs | Shared polling |
| identity.users / identity.groups / identity.current | Local accounts and effective credentials | Bounded snapshots |
| services | Linux systemd D-Bus | Shared polling reconciliation |
| capabilities | Dynamic native capability inventory | Shared polling |
| diagnostics | Broker runtime and collection counters | On demand or polling |
| process.lifecycle / network.lifecycle | Explicitly enabled optional Linux eBPF | Shared native events |

Descriptors and capabilities determine actual host availability. This inventory is not a runtime validation claim. Environment variables and logs are not collected. Process enrichment requires explicit fields: `executable`, `arguments`, `read_bytes`, `write_bytes`, `cgroup`, `cpu_cores`. Typed process actions require `--allow-process-control`, the complete stable identity, and native permission.

## Default limits

Pages default to 256 records, with a 4096 maximum. Native snapshots cap at 65536 records and 8 MiB each. Combined retained snapshots cap at 32 MiB. The runtime allows 16 compatible collector groups, 32 subscriptions, and four concurrent polling workers. One 25 ms scheduler coordinates collection; no ticker runs per subscriber. Requested sampling intervals range from 250 ms to 60 seconds. Collection deadlines default to five seconds.

Each group retains at most 1024 journal batches, 512 KiB, and 60 seconds. Queries share work only with equal probe, fields, and selectors. Subscriber queues are bounded. Overflow ends delivery with explicit gap or resynchronization status. Subscriber intervals govern delivery from the shared source journal. Full-record updates favor simple reconstruction; measured costs belong in performance documentation.

Resource IDs include native lifetime tokens. Snapshot markers and chunks share one baseline sequence. Subsequent journal batches increment sequence by one. A new broker instance never claims continuity with an old instance. Incomplete native scans retain unseen previous records with explicit partial metadata, rather than inventing exits.

A new probe must document units, identity, coverage, sensitive fields, native resource bounds, cancellation limits, and loss semantics. It must close owned handles and never turn permission failures into fabricated empty success.
