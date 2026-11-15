# node_exporter collectors: native resource evidence for Broker

## Decision and status

Use `prometheus/node_exporter` as a source map for **native host facts**, not as a Broker runtime, protocol, dependency, or server. Keep Broker's typed snapshots, shared polling, scoped authority, bounded work, and SDK reconstruction. Do not add an HTTP metrics endpoint, scrape Prometheus exposition, install an exporter, or copy upstream implementation or assets.

This is read-only source research inspected on **2026-11-15**. Temporary private checkouts under `.research/node-exporter/` were removed after the report was published. No exporter, collector, build, test, formatter, linter, native probe, privileged action, or host configuration change was run during this research. Cloning and reading source were the only upstream execution-independent activities. Proposed slices and budgets below are design recommendations, not measured performance or advertised capabilities.

The most useful findings are:

1. Broker already has cumulative per-logical-CPU time, physical-memory total/available, swap total/free, mount capacity/inodes, basic disk I/O, and interface traffic/error counters. These are not new collector opportunities.
2. Missing high-value facts are field-level availability, sample-clock evidence for non-host rates, memory breakdown, Linux PSI, disk queue/service-time counters, interface drops, optional CPU frequency, and selected service/process limit evidence.
3. Rich colored bars must not invent cache, buffer, pressure, frequency, or quota segments from existing total/available values. Existing values support an explicitly labeled used/available view, not a complete memory taxonomy.
4. node_exporter's `processes` collector reports **aggregate host process/thread counts**. Its default `process_*` instrumentation measures **the exporter itself**. `ncabatoff/process-exporter` reads individual Linux processes but publishes configured **group aggregates**, not Broker-style process lifetimes.
5. Exporter defaults are not Broker safety defaults. Native `Update` has no context, collector fan-out is concurrent, Linux filesystem timeout does not interrupt `statfs`, and cpufreq's parser fans out per CPU. Broker must retain its stronger admission and cancellation model.

## 1. Pinned primary sources and licenses

| Source | Inspected revision | Provenance and license |
| --- | --- | --- |
| `prometheus/node_exporter` | `8b576ba992d5ccfe0012f889138b9c8a594f91a7`, current `master` returned by GitHub on inspection; commit dated 2026-11-10 | [Commit][ne-revision]. Apache-2.0: [LICENSE lines 1–5, 89–128][ne-license]. [NOTICE lines 1–17][ne-notice] identifies Prometheus/SoundCloud and included MIT components. This pins source, not a release or installed binary. |
| `prometheus/procfs` | `v0.23.0`, checkout `98e16a16034c77c1277b41cc21915b70fa4631bc` | node_exporter's [go.mod lines 5–31][ne-deps] pins this dependency. [PSI parser lines 1–12][pf-license] carries Apache-2.0. Its parser APIs are evidence, not a proposal to add the module. |
| `ncabatoff/process-exporter` | `e52ab0a1c03d6baf8ed60154c254ecc0008549f3`, current `master` returned by GitHub on inspection; commit dated 2025-04-21 | [Commit][pe-revision]. [MIT license lines 1–21][pe-license]. Inspected only to resolve host-versus-process scope and identify native enrichment sources. |
| Broker | Working tree observed during the current resource/UX wave | Current [wire schema](../../api/proto/broker/v1/broker.proto), [metrics contract](../metrics.md), [probe map](../probes.md), and source cut points below. This research does not assert that concurrent wave changes are already published or accepted on every native platform. |

No upstream code or assets enter the public report or production tree. This document independently describes interfaces, units, source behavior, and design consequences. Any future code reuse or new native library/helper would require a separate dependency and license decision.

node_exporter describes itself as a hardware/OS exporter for Unix-like kernels and recommends a different project for Windows [README lines 10–16][ne-purpose]. That recommendation does **not** authorize adding `windows_exporter`; use Broker's existing Windows providers and actual capability evidence.

## 2. Actual registrations and platform boundaries

The source registry creates flags and factories, honors explicit enable/disable state, and caches initialized collector instances [collector.go lines 46–136][ne-registry]. Availability depends on **filename OS suffixes, build tags, cgo imports, native facilities, and permissions**, not just the README table. For example, Linux cpufreq is registered under the `!nocpu` build tag, and Darwin CPU/memory implementations import C [CPU][ne-cpu-darwin] [memory][ne-memory-darwin]. Compile-time presence is not runtime acceptance.

The table covers collectors relevant to this work, not every exporter subsystem. “On” means the source registration's default; subfeatures can remain opt-in.

| Actual collector | Default | Relevant platform and native source | Registration/source evidence |
| --- | --- | --- | --- |
| `cpu` | On | Linux `/proc/stat`; Darwin Mach `host_processor_info`; other Unix variants have separate files. No Windows provider here. | [Linux lines 69–70, 378–405][ne-cpu]; [Darwin lines 58–81, 104–115][ne-cpu-darwin] |
| `cpufreq` | On | Linux sysfs frequency attributes; Solaris has a separate registration. No Darwin frequency collector. CPU-info enrichment is a separate Linux opt-in. | [Linux lines 14, 33–34, 52–130][ne-frequency]; [Solaris lines 14–36][ne-frequency-solaris]; [CPU-info flags lines 61–65][ne-cpu-flags] |
| `meminfo` | On | Linux `/proc/meminfo`; Darwin Mach VM statistics, `hw.memsize`, `vm.swapusage`; separate BSD/AIX implementations. | [common lines 14, 29–55][ne-memory-common]; [Linux lines 43–100][ne-memory-linux]; [Darwin lines 43–87][ne-memory-darwin] |
| `pressure` | On | Linux `/proc/pressure/{cpu,io,memory,irq}` when kernel/configuration expose them. | [lines 29–52, 98–152][ne-pressure] |
| `stat`, `vmstat` | On | Linux system scheduler/process counters and selected VM counters; not individual process telemetry. | [stat lines 34–72, 88–102][ne-stat]; [vmstat lines 35–43, 55–82][ne-vmstat] |
| `filesystem` | On | Linux mountinfo plus `statfs`; Darwin `getmntinfo(MNT_NOWAIT)` plus Foundation capacity query. | [common lines 94–95, 183–237][ne-filesystem]; [Linux lines 111–156, 182–197][ne-filesystem-linux]; [Darwin lines 27–46, 63–107][ne-filesystem-darwin] |
| `diskstats` | On | Linux `/proc/diskstats`, optional udev/sysfs metadata; Darwin `github.com/lufia/iostat`. | [Linux lines 85–86, 273–345][ne-disk]; [Darwin lines 22, 40–42, 53–163][ne-disk-darwin] |
| `netdev` | On | Linux rtnetlink by default, optional `/proc/net/dev`; separate Darwin/BSD/AIX implementations. | [common lines 14, 49–50, 109–153][ne-netdev]; [Linux lines 28–52, 106–138][ne-netdev-linux] |
| `systemd` | Off | Linux systemd D-Bus, loaded/filter-matching units; optional task/restart/start-time subfeatures. | [lines 42–58, 85–86][ne-systemd-flags]; [lines 438–491][ne-systemd-scope] |
| `processes` | Off | Linux aggregate process/thread states and host PID/thread limits; scans tasks. | [lines 32–112, 117–185][ne-processes] |
| `filefd` | On | Linux `/proc/sys/fs/file-nr`, host allocated/maximum file handles. | [lines 29–38, 46–90][ne-filefd] |
| `cgroups` | Off | Linux `/proc/cgroups` subsystem summary; not per-cgroup CPU/memory limits. | [lines 33–70][ne-cgroups] |
| `hwmon`, `thermal_zone`, `rapl` | On | Linux hwmon/thermal/powercap sysfs; hardware, driver, permission, and optional-file dependent. | [hwmon lines 34–51, 434–447][ne-hwmon]; [thermal lines 42–43, 74–114][ne-thermal-zone]; [RAPL lines 39–40, 67–99][ne-rapl] |
| `thermal` | On | Darwin power-limit ratios; arm64 adds manually declared IOHID event APIs, while amd64's temperature method returns no samples. Not portable CPU frequency. | [common lines 18–44, 65–67, 116–138][ne-thermal-darwin]; [arm64 lines 14–42, 67–159][ne-thermal-arm64]; [amd64 lines 14–22][ne-thermal-amd64] |
| `edac`, `kernel_hung` | On | Linux cumulative hardware-error/hung-task evidence when present. | [EDAC lines 43–76, 100–135][ne-edac]; [hung tasks lines 33–64][ne-hung] |
| `swap` | Off | Linux per-swap-file/device capacity, usage, and priority. Host swap capacity already exists separately. | [lines 37–38, 62–126][ne-swap] |
| `perf`, `drm` | Off | Linux explicit perf instrumentation; AMD GPU-specific DRM implementation. Neither supplies a generic cross-platform GPU metric. | [perf lines 35–47, 177–181][ne-perf]; [DRM lines 35–36, 94–113][ne-drm] |
| `nvme` | On | Linux NVMe controller/namespace inventory and capacity. Namespace usage defaults on and can query the controller. Not a universal SMART/health collector. | [lines 29–74, 90–132][ne-nvme] |

The README explicitly identifies cardinality, runtime, and host resource demand as reasons for disabled defaults [lines 185–202][ne-optional]. Those are useful cautions, not proofs that enabled-by-default collectors meet Broker budgets.

## 3. Host metrics are not process metrics

There are three separate meanings:

- **Host facts:** `node_cpu_seconds_total`, `node_memory_*`, disk/interface totals, pressure, mounts, and hardware counters describe the source-visible machine/kernel scope. Container deployment can accidentally observe the container rather than the intended host; upstream explicitly warns about namespaces and mounts [README lines 34–45][ne-host-scope]. Broker must preserve its own actual host/boot/namespace evidence rather than emulate upstream path flags or `setns` behavior.
- **Exporter self-observation:** node_exporter's separate exporter registry constructs `NewProcessCollector` with default options alongside Go runtime metrics [node_exporter.go lines 40–63][ne-self]. These `process_*` metrics are not an inventory of arbitrary host PIDs.
- **Host process aggregates:** the optional `processes` collector returns state counts, thread counts, `threads-max`, and `pid_max`; it scans `/proc/PID/task` but publishes no per-PID CPU/RSS rows [processes_linux.go lines 56–112, 117–185][ne-processes]. It is not a replacement for Broker's `processes` probe.

`process-exporter` is the closer reference for individual Linux reads. Its identity includes PID and boot-relative start ticks [proc/read.go lines 18–25][pe-identity]. CPU, faults, context switches, memory, descriptor counts, limits, and optional `smaps_rollup` come from procfs [lines 407–437, 487–528][pe-read]. However, published metrics use `groupname`, optionally `threadname`, and accumulated group counters [README lines 216–225, 325–343][pe-groups]; [grouper.go lines 97–101][pe-accumulation]. They must not be attached to one Broker `ProcessRef` or treated as a stable service invocation.

Its configuration can force one group per PID/start time, but explicitly warns about resulting cardinality [README lines 106–122][pe-cardinality]. Its documented unreadable-I/O behavior can emit constant zero [lines 235–250][pe-io]. Broker should borrow **native source ideas**, not that missingness policy, fixed clock-tick assumptions, grouping policy, or Linux-only scope. Existing optional CPU/RSS/I/O/thread fields and current-wave portable `cpu_cores` work remain Broker-owned and are not new node_exporter features.

## 4. Domain-by-domain gap map

### 4.1 CPU time, per-core frequency, and colorful segments

**Already present.** `CPU` has a logical index and cumulative user/system/idle/iowait/nice/irq/softirq/steal nanoseconds. `Host` carries visible logical count and native monotonic time [broker.proto lines 263–317](../../api/proto/broker/v1/broker.proto#L263-L317). Broker's [metrics contract](../metrics.md#host-and-cpu-fields) documents the aggregate sentinel, sparse logical indices, native precision, and unavailable Darwin/Windows modes. Do not re-propose CPU time or pretend logical indices already describe physical packages, performance/efficiency classes, or frequency domains.

**Reusable native facts.** Linux node_exporter emits per-CPU cumulative mode seconds. Guest and guest-nice are also contained in user/nice and therefore are separate diagnostic counters, not extra stacked segments [cpu_linux.go lines 390–405][ne-cpu]. A mutually exclusive eight-mode stack can use the existing base modes; adding guest again double-counts. Never combine Broker's aggregate CPU row with its component per-CPU rows.

**Genuinely missing.** Optional current/average/minimum/maximum frequency, scaling-current/policy bounds, governor, and observed topology/online state. Upstream distinguishes CPU-info MHz converted to Hz from sysfs cpufreq gauges; frequency origin matters. The sysfs collector multiplies kHz by 1,000 and emits only present values [cpufreq_linux.go lines 58–115][ne-frequency]. Its descriptor namespace can change specifically to avoid collision with CPU-info frequency [cpufreq_common.go lines 23–86][ne-frequency-names]. Broker should use distinct typed source/semantic fields, not upstream compatibility prefixes.

A scaling-current reading is not proof of instantaneous executed cycles, guaranteed entitlement, or a measured per-core average. Related CPUs can share a policy. The pinned parser exposes `related_cpus` and governor/driver data, skips missing/denied/EAGAIN/`<unknown>` numeric values, and starts one parser goroutine per CPU [system_cpu.go lines 234–319][pf-frequency]. Preserve unknown, policy membership, units, and source. Do not multiply a guessed “base GHz” by utilization.

**Reset difference.** Upstream caches CPU counters, resets after a sufficiently large idle decrease, retains prior values for smaller backwards movements, and prunes offline CPUs [cpu_linux.go lines 411–497][ne-cpu-resets]. That is exporter smoothing, not a native truth contract. Broker/SDK should invalidate the affected rate baseline instead of silently freezing a counter. Linux iowait must not be treated as universally strictly increasing. A colorful segment with invalid continuity is a gap, not an idle sample.

### 4.2 Physical memory, swap, and pressure

**Already present.** Physical total/available, swap total/free, and load averages. Optional per-process RSS/virtual size describe another scope. Available memory is an OS estimate, not simply free pages; RSS is not a host memory category or a portable physical-footprint number.

**Small missing breakdown.** Linux `MemFree`, `Buffers`, `Cached`, `SReclaimable`, `SUnreclaim`, `Shmem`, `Dirty`, and `Writeback` support useful diagnosis [meminfo_linux.go lines 69–74, 96–100, 120–180][ne-memory-linux]. Broker already invokes `mem.VirtualMemoryWithContext` but retains only `Total` and `Available` [memory_other.go lines 13–18](../../internal/platform/host/memory_other.go#L13-L18). Additional Linux facts need not require a new sampling pass, exporter, or dependency.

For Darwin, upstream reads public Mach VM statistics and reports active, inactive, wired, compressed, free, internal, and purgeable categories [meminfo_darwin.go lines 43–87][ne-memory-darwin]. Broker's current typed Mach path obtains total and free-plus-inactive available memory [mach_darwin.go lines 170–199](../../internal/platform/host/mach_darwin.go#L170-L199). A separately reviewed VM_INFO64 extension could expose useful missing gauges; it must validate the public layout, page size, optional fields, and cleanup. Do not paste cgo layouts into Broker's existing pure-Go binding convention.

**Bar semantics.** `total - available` can be labeled “used (total − available).” It cannot be split honestly into cache/buffer/wired/compressed without native fields. Memory categories overlap: do not stack all meminfo or Mach gauges and claim they partition total. Keep native categories inspectable; define an explicit, non-overlapping display model separately, with residual/unknown when necessary. Do not equate swap capacity, commit limit, virtual size, RSS, or compressed memory. Upstream Darwin fields named `swapped_in/out_bytes_total` actually use VM `pageins/pageouts`; their labels are not sufficient reason to relabel those native counters as literal swap-device traffic [lines 75–86][ne-memory-darwin].

**Pressure is a distinct missing fact.** Linux PSI totals are microseconds; averages are native percentages over 10/60/300 seconds. `some` means at least some tasks stalled, while `full` means all non-idle tasks stalled simultaneously [proc_psi.go lines 16–55][pf-psi]. node_exporter converts totals to cumulative seconds and exposes CPU `some`, memory/I/O `some` and `full`, and optional IRQ `full`; it does not export the native averages [pressure_linux.go lines 98–152][ne-pressure]. Broker can preserve both cumulative stall nanoseconds and native rolling percentages in a small optional pressure resource.

System-level CPU `full` is undefined even when a kernel returns compatibility zero [Linux PSI documentation lines 37–65][kernel-psi]. Do not fabricate it. IRQ has no `some` record in the inspected exporter. Kernel support, CONFIG_PSI, disabled PSI, individual missing resources, and denied reads remain distinct. No boot-parameter changes or PSI trigger writes are implicit reads. Per-cgroup PSI is another scope and requires qualified cgroup identity; host pressure does not attribute causality to one process.

Optional `/proc/vmstat` OOM/page-fault/swap counters complement PSI but do not replace it. Upstream deliberately exports selected vmstat fields as **untyped**, despite many having counter semantics [vmstat_linux.go lines 35, 55–80][ne-vmstat]. Broker must assign units and monotonicity from the selected native field, not from an exporter suffix/type guess.

### 4.3 Filesystem capacity, inodes, and mounts

**Already present.** `Filesystem` includes device label, mount, type, total/free/available bytes, total/free inodes, and read-only state [broker.proto lines 320–339](../../api/proto/broker/v1/broker.proto#L320-L339). These do not describe directory ordering, recursive disk usage, quotas, physical disks, or a rooted browsing grant.

Upstream uses different free and caller-available gauges and emits a separate per-mount `device_error` before omitting unreadable capacity [filesystem_common.go lines 102–154, 183–237][ne-filesystem]. The low-cost Broker gap is **per-record/per-field availability and classified native failure**, not another capacity collector. Plain scalar zeros plus batch-wide prose cannot precisely tell a GUI or agent which mount has a measured zero, denied stat, unsafe source, or unavailable inode count.

If `0 <= available <= free <= total` is proven, an honest three-way byte bar can show allocated `total - free`, reserved/unavailable-to-caller `free - available`, and caller-available `available`. Reject invalid inputs rather than wrap unsigned subtraction. A filesystem with unsupported inode accounting does not have zero inodes.

Do not copy upstream's broader Linux stat policy. It reads PID 1 mountinfo, falls back to self mountinfo only on missing input, and invokes path-based `statfs` [filesystem_linux.go lines 111–156, 182–197][ne-filesystem-linux]. Broker already uses a complete bounded self-mount table and blocks unsafe/covered/remote usage paths; [its existing policy](../metrics.md#filesystems) is stronger and must remain intact. Mount namespace, mount ID/incarnation, major/minor, and mount-to-device relations belong to the storage identity slice, not matching path strings.

Darwin upstream combines `MNT_NOWAIT` mount statistics with `NSURLVolumeAvailableCapacityForImportantUsageKey` [filesystem_macos.go lines 27–46, 63–107][ne-filesystem-darwin]. Its `purgeable_bytes` metric is described as **available including purgeable**, not an independently additive amount [filesystem_common.go lines 132–135][ne-filesystem]. That optional query has different freshness/cost semantics; do not subtract it from capacity, call it actual freed space, or add it to Broker's cached capacity path without a separate bounded read decision.

### 4.4 Disk I/O and storage health

**Already present.** Read/write bytes, completed read/write operations, and native `io_time_ms`. Linux sectors use 512-byte accounting sectors, not physical block size. Disk names and counters can reset or be reused. Broker already documents partition/parent double counting and platform-specific I/O-time meanings [metrics.md](../metrics.md#disk-counters).

**Low-cost missing Linux fields from the same file.** Cumulative read/write service milliseconds, current I/Os in progress, weighted I/O milliseconds, merged operations, and version-gated discard/flush counters. Upstream distinguishes the in-progress **gauge** from cumulative counters and stops at the actually supplied column count [diskstats_linux.go lines 113–214, 320–345][ne-disk]. Broker's parser currently selects only five values after the device identity [native_linux.go lines 367–398](../../internal/platform/host/native_linux.go#L367-L398). Optional additional fields can reuse that bounded read.

SDK can derive bytes/s, operations/s, and an explicitly labeled interval mean service time from compatible counter deltas. Zero completed operations means mean time is unavailable, not a division by zero or a measured zero-latency request. Weighted I/O time and busy time are not interchangeable, and neither is universally “disk saturation.” Do not label Darwin's sum of overlapping read/write service time as Linux busy percentage. Do not invent Windows `io_time_ms` when its provider does not supply it.

Optional native disk errors/retries exist in the Darwin exporter wrapper [diskstats_darwin.go lines 137–176][ne-disk-darwin], but adopting those requires confirming the corresponding existing Broker IOKit properties and units; the wrapper is not a new dependency recommendation. Linux diskstats supplies no universal physical-medium error count. NVMe controller/namespace metadata, MD/Btrfs/ZFS counters, SMART, and complete storage topology are separate provider-specific work. In particular, the inspected NVMe collector's namespace-usage flag warns that reading `nuse` makes the kernel query hardware [nvme_linux.go line 29][ne-nvme]. A sysfs filename alone does not prove an inexpensive cached read.

### 4.5 Network counters and transport evidence

**Already present.** Interface index/name/MAC/MTU/admin-up/addresses, received/transmitted bytes and packets, and received/transmitted errors [broker.proto lines 358–385](../../api/proto/broker/v1/broker.proto#L358-L385). Existing routes, neighbors, socket rows, and qualified socket owners should be reused. They are not supplied by process-exporter, and adding a metrics representation would duplicate current probes.

**Small missing facts.** RX/TX drops, multicast/collisions and selected detailed error counters are already in the same rtnetlink statistics structure. node_exporter prefers 64-bit stats and converts 32-bit fallback counters without changing their effective width [netdev_linux.go lines 64–92, 106–138][ne-netdev-linux]. Broker currently decodes only the first six counter fields [decode.go lines 101–109, 271–284](../../internal/platform/linuxnetwork/decode.go#L271-L284). Add optional drops and source width/reset evidence before pursuing generic driver statistics.

Semantics must remain native. Upstream's default legacy view combines RX dropped plus RX missed errors and combines several detailed errors; the detailed flag changes that meaning [netdev_common.go lines 35–36, 120–123, 209–242][ne-netdev-legacy]. Do not compare a raw kernel `rx_dropped` field with that legacy aggregate under the same name. A drop counter is not a packet-loss percentage without compatible denominator/scope evidence.

Interface names and ifindices can be reused; a rename is not necessarily a new device. Rates need namespace and observed interface incarnation, counter width, and source continuity. Bounds, hotplug, 32-bit wrap, driver reset, and missing statistics produce a new baseline rather than a negative rate. Host TCP retransmit/protocol counters, softnet pressure, and conntrack usage/max are useful later scoped diagnostics [README lines 137, 159, 169–170][ne-host-collectors]; they do not attribute failure to a socket, prove a remote outage, or authorize active network tests. Optional ethtool/driver fields remain an independently bounded, platform/permission-qualified provider.

### 4.6 Services and systemd

**Already present.** Manager/scope-qualified service name, description, load/active/sub-state, observed MainPID and direct dependency names [broker.proto lines 473–495](../../api/proto/broker/v1/broker.proto#L473-L495). Existing separately authorized service control is not a metrics feature. Darwin launchd and Windows SCM semantics remain their own providers; systemd properties do not become fictional portable fields by renaming them.

**Useful selected Linux reads.** `Type`, `NRestarts`, `ActiveEnterTimestamp`, `TasksCurrent`, and `TasksMax` have direct systemd D-Bus sources in the exporter [systemd_linux.go lines 272–307, 347–397][ne-systemd-properties]. Task/restart/start-time metrics are opt-in. Upstream notes `NRestarts` needs systemd 235 and omits `MaxUint64` task values [same source][ne-systemd-properties]. Preserve unsupported, denied, unavailable, finite zero, and native infinity/unset separately. Do not turn infinity into a huge utilization denominator or a false zero limit.

A bounded, selected-service inspection is preferable to new D-Bus property calls for every row at every UI refresh. Use Broker's existing manager/scope/lifetime validation and exact property whitelist. `NRestarts` needs manager/unit-counter continuity; a host boot alone is not enough to prove it never reset. `ActiveEnterTimestamp` is wall-clock state-transition evidence, not a process start token or a guaranteed service invocation identity.

node_exporter filters loaded units and defaults to excluding automount/device/mount/scope/slice units [flags][ne-systemd-flags] [filter][ne-systemd-scope]. It does not supply a complete installed-unit catalogue, per-unit CPU/RSS here, structured logs, application health, or all-user services. Its optional direct private systemd connection is explicitly root-requiring and discouraged; Broker must not adopt it.

### 4.7 Hardware, sensors, thermal limits, and energy

**Missing but useful, separately optional.** Linux temperature/fan/power gauges and sensor alarm/fault flags. `hwmon` reads driver files; upstream handles a documented EAGAIN problem with one bounded 128-byte syscall read rather than an indefinitely polling `os.ReadFile` [hwmon_linux.go lines 70–106][ne-hwmon-read]. Celsius/volts/amps scale milli-units; energy/power scale micro-units; fan RPM and alarm flags have different semantics [lines 265–335][ne-hwmon-units]. A fixed whitelist of typed sensor kinds is preferable to dynamically dumping arbitrary numeric sysfs properties into shared snapshots.

Sensor names are not unique lifetimes. Linux hwmon numbering depends on module order, and the inspected source derives device names and resolves collisions [hwmon_linux.go lines 358–409, 450–505][ne-hwmon-identity]. Preserve a source-qualified sensor identity separately from its display label. Driver disappearance, inaccessible attributes, and duplicate names must not become zero degrees or merged samples. Thermal-zone cooling states are native throttle states, not temperatures, RPM, or percentages [thermal_zone_linux.go lines 55–68, 84–114][ne-thermal-zone].

RAPL exposes cumulative microjoules converted to joules and can be denied by powercap permissions [rapl_linux.go lines 67–99][ne-rapl]. The parser also reads `max_energy_range_uj` [class_powercap.go lines 28–33, 64–75, 90–94][pf-rapl]. Energy wraps need explicit modulus/continuity evidence before a power rate; an arbitrary counter decrease must not be guessed into watts. Parent/package and child/domain energy values can overlap; do not sum every zone as total machine power.

**Darwin boundary.** The public-header IOPM path reports CPU scheduler/speed limit ratios and available CPU count, not per-core Hz. Upstream explicitly notes Apple Silicon lacks that power-status source [thermal_darwin.go lines 18–44, 65–67, 116–138][ne-thermal-darwin]. Its arm64 temperature path manually declares IOHID event-system/service APIs and vendor matching constants [thermal_darwin_arm64.go lines 24–42, 67–105][ne-thermal-arm64]. This source alone does **not** establish an acceptable documented public ABI for Broker. Do not adopt that path, private SMC, entitlements, elevation, or a shell utility to fill missing Darwin temperatures. The amd64 temperature implementation emits no data [thermal_darwin_amd64.go lines 14–22][ne-thermal-amd64].

GPU monitoring is not portable in this reference: DRM is AMD-specific and NVIDIA is directed to a different exporter [DRM source][ne-drm] [README lines 13–16][ne-purpose]. No GPU daemon or dependency is required by this report.

### 4.8 Resource limits and process enrichment

node_exporter's `filefd` reads global allocated/maximum file handles, not each process's descriptor limit [filefd_linux.go lines 46–90][ne-filefd]. Its `processes` limits are host `threads-max` and `pid_max`, not a user's `RLIMIT_NPROC`, a cgroup's `pids.max`, or an individual process entitlement [processes_linux.go lines 86–112][ne-processes]. Its `cgroups` collector reports subsystem counts/enabled state, not `cpu.max`, effective cpusets, memory limits, or resource usage [cgroups_linux.go lines 37–70][ne-cgroups].

Useful missing Linux selected-process reads are `/proc/PID/limits`, bounded descriptor counting, minor/major faults, voluntary/involuntary context switches, and optional `smaps_rollup`. process-exporter demonstrates those native paths [proc/read.go lines 407–437, 487–528][pe-read]. Keep them behind explicit fields or selected detail, with complete `ProcessRef` revalidation before and after. Do not add task/FD/smaps scans to ordinary process inventory. Do not reinterpret RSS as PSS. Report per-field denials rather than discarding otherwise usable process rows.

Cgroup v2 effective limits/pressure belong to the existing [host diagnostics plan](../plans/host-diagnostics-services-logs.md#51-process-thread-pressure-and-limit-reads), not to a broad exporter import. Preserve visible ancestor constraints, hierarchy/controller identity, namespace, infinity, local versus hierarchical counts, and hotplug/replacement. Process membership text is not a resource-group object or authority. Darwin has no generic cgroup equivalent; Windows job objects need their actual permitted handles and native scope. These are distinct providers, not one renamed Linux structure.

### 4.9 Errors: metric evidence versus collection failure

Keep two error planes separate:

1. **Observed system facts:** NIC errors/drops, EDAC corrected/uncorrected events, device errors, OOM counts, and cumulative hung detections. These need their own native unit, scope, reset identity, and observation interval. EDAC is driver/controller-specific [edac_linux.go lines 43–76, 100–135][ne-edac]. Hung tasks are detections since boot, not the number currently hung or proof of a specific victim [kernel_hung_linux.go lines 48–64][ne-hung]. An OOM increment alone proves neither a process identity nor the cause of one service exit.
2. **Collection status:** unsupported facility, not present, not requested, permission/policy denied, malformed native input, resource cap, deadline/cancellation, or incomplete enumeration. node_exporter emits collector success and duration; `ErrNoData` maps to success zero and does not erase metrics already emitted [collector.go lines 158–198][ne-execute]. A success bit is not per-field coverage or evidence of system health.

Broker already has classified errors, capabilities, batch limitations, and optional `enumeration_complete`. Preserve the distinction between **complete enumeration with unavailable fields** and **incomplete enumeration that cannot prove removal** [broker.proto lines 185–203](../../api/proto/broker/v1/broker.proto#L185-L203). Add bounded structured field/status detail where needed; do not force GUI/agents to parse free-form limitation text. Do not label “collector succeeded” as “all readings known” or “machine healthy.”

## 5. Counter-to-rate ownership and continuity

Upstream principally exports raw gauges/counters. Its example recording rules compute `rate(...)` outside the collector and separately normalize by CPU count [example-rules.yml lines 4–18][ne-rules]. Broker need not copy PromQL, install Prometheus, or inherit reset extrapolation intended for long time-series queries.

| Owner | Responsibility |
| --- | --- |
| Broker native probe | Read actual counters/gauges, units, source, scope, entity identity, sample/clock evidence and availability. Own native admission and reset-sensitive state that requires inaccessible native timing. Existing process `cpu_cores` belongs here. |
| Runtime | Share compatible polling, preserve instance/source generation and ordered baselines/deltas, expose gaps/resynchronization, and bound retained data. A delivery delta is not a counter delta or a rate. |
| SDK | Reusable, bounded host/disk/network rate and display-data helpers once adequate clock/identity evidence is available. Retain raw values and validity reasons. Never run another native collector. |
| Console/GUI | Format quantities, render semantic segments and bounded histories, distinguish stale/unknown from zero, and label normalization. Do not independently redefine native counter semantics. |
| Agent/orchestrator | Consume the same typed evidence/derivations; retain incident history or fleet policy outside transient Broker. A derived rate does not create mutation authority or causal proof. |

For a cumulative counter `C`, a compatible rate is `(C2 - C1) / elapsed_monotonic_seconds`. Subtract checked integers before converting to floating point. CPU cores use CPU-nanosecond deltas divided by elapsed nanoseconds; `1.0` is one logical CPU and process CPU can exceed `100%`. A host-normalized percentage additionally needs a compatible, known same-host denominator. Never clamp the numeric process value to one core.

A usable pair requires the same host/boot, relevant namespace, native source and semantic version/width, runtime/source generation, entity lifetime/incarnation, and clock domain. Require advancing sample time, present counters, finite conversion, an explicitly permitted age/gap, and no relevant delivery or native visibility discontinuity. First sample, PID/device/interface reuse, decreased counters, source replacement, long gap, or missing samples produce **unknown plus a fresh baseline**, not zero, negative throughput, guessed wrap, or interpolation. Unchanged known counters over a valid interval produce known zero. Prune state after entity disappearance; cap both histories and retained identities.

**Current concrete timing gap:** `Host.monotonic_ns` exists, but `Batch.collection_start/end_unix_nano` are wall clocks and `interval_ms` is the intended interval [broker.proto lines 315–317, 749–759](../../api/proto/broker/v1/broker.proto#L749-L759). Disk/network batches have no corresponding native monotonic sample field. Client receive time is not remote sample time, and pairing another probe's host clock does not create an atomic sample. Add source-clock evidence or derive rates inside the owning native probe before advertising strict shared disk/network rates. Rate state must reset on source-generation change even if machine identity did not change.

For segmented bars, document the denominator: elapsed time, observed accounting-total delta, visible host CPU count, or a proven effective quota are different choices. CPU modes, guest overlap, unavailable modes, memory overlap, filesystem reservations, energy domains, and disk service/busy time must remain explicit. Color cannot compensate for unknown units or an invented denominator.

## 6. Budgets, cancellation, concurrency, and dependencies

### Source behavior to learn from, not copy

- `Collector.Update` takes only a metrics channel; `NodeCollector.Collect` launches one goroutine per enabled collector and waits for all [collector.go lines 145–183][ne-concurrency]. No caller context or hard per-collector deadline is passed through this interface.
- Collector instances are shared from the initialized-collector cache [lines 119–134][ne-registry]. Overlapping scrapes can reach shared collectors; individual mutexes protect selected state, not a universal single-flight budget.
- HTTP uses `MaxRequestsInFlight` and `ContinueOnError` [node_exporter.go lines 147–170][ne-http]. This is HTTP admission, not proof that timed-out or disconnected requests terminate native work. Filtered handlers are created on demand [lines 106–114][ne-http-filter]. Do not treat that arrangement as Broker's bounded native-worker ownership model.
- Linux filesystem has a four-worker default and five-second stale-mount timer, but the watcher only marks a mount for future exclusion. The current `statfs` and `GetStats` wait still must finish [filesystem_linux.go lines 40–108, 117–179][ne-filesystem-linux]. A timer is not syscall cancellation.
- procfs cpufreq starts a goroutine for each CPU and waits for all. Its comment notes that some accesses intentionally incur about 50 ms delay [system_cpu.go lines 234–260][pf-frequency]. That comment is source evidence of possible cost, not a universal measured latency bound.
- Bounded hwmon reads avoid one known EAGAIN polling failure [hwmon_linux.go lines 84–106][ne-hwmon-read]. They still do not prove an arbitrary driver syscall can be interrupted.
- systemd collection fans out subcollectors but uses `context.TODO()` for connection, listing and property requests [systemd_linux.go lines 224–259, 276–301, 438–450][ne-systemd-concurrency]. Broker must use its own caller-bounded D-Bus owner and selected property budget.

### Broker constraints to retain

Existing host probes have a two-second maximum, earlier caller deadlines, 65,536-record caps, bounded native input/allocation, and one process-wide native worker gate per kind. A cancelled caller can return while the uncancellable native call retains its admission slot; later callers cannot accumulate blocked workers [host.go lines 119–155](../../internal/platform/host/host.go#L119-L155), [metrics.md](../metrics.md#bounds-and-cancellation). Runtime already bounds collector groups, polling workers, subscriptions, queues, pages and retained snapshots [probes.md](../probes.md#default-limits).

New read slices must fit these constraints or negotiate a distinct, explicitly bounded optional provider. Do not put all sensors/frequencies/services under a compulsory 250 ms poll. Reuse an existing file read before adding new calls; split low-cadence static metadata from changing gauges. Proposed initial policies are:

- Memory breakdown and additional disk/link counters: reuse the existing bounded native pass, with optional fields and no extra per-process work.
- PSI: read only the fixed supported resource filenames, bound bytes/lines and output, and check context between reads. A missing optional resource need not discard successful resources.
- Frequency/sensors: explicit fields/capability, bounded entity/attribute counts and byte totals, one admitted owner, cancellation checks between calls, conservative cadence such as one second or slower after profiling. No per-CPU/per-sensor unbounded goroutine fan-out.
- Service/process detail: selected identities and whitelisted fields, finite property/file/FD counts, native permission checks, lifetime validation, and separate expensive-detail admission. Never scan all tasks, FDs, or memory maps for a compact table.
- Native calls that cannot cancel: retain the original resource charge until the call returns; no helper goroutine per retry, hidden queue, shell fallback, or privilege activation.

### Dependency/effect gates

The reference imports Prometheus client/model/common/toolkit, procfs, systemd/dbus, rtnetlink/netlink/ethtool, platform libraries, and a Darwin iostat wrapper [go.mod lines 5–31][ne-deps]. None is automatically approved for Broker. Existing direct native interfaces and selected current dependencies usually cover the small slices above.

Read-only collection must not adopt upstream operational guidance to change `perf_event_paranoid`, `CONFIG_PSI`, file modes, capabilities, mount namespaces, or powercap permissions. Perf opens instrumentation resources and is configuration/security-dependent [perf_linux.go lines 177–181][ne-perf]; it is not a passive replacement for CPU time. Upstream's root-requiring private systemd path remains excluded. `timex` may require extra container capability according to [README lines 75–76][ne-host-scope]; do not acquire it automatically. Textfile collection reads externally generated metrics and is not proof of native collection provenance [README lines 171–175][ne-host-collectors]. Do not introduce a script/plugin ingestion boundary to fill missing native facts.

## 7. Cardinality and collection-cost discipline

| Dimension | Useful bound and consequence |
| --- | --- |
| Logical CPUs × supported modes | Linear host history; do not add aggregate plus component totals. Topology/frequency policy metadata changes less often than CPU time. |
| Mounts × capacity/inode/status fields | Keep native mount records distinct; bind mounts are not extra physical capacity. Never stat an unsafe or remote path merely because it is present. |
| Block devices × optional counters | Keep partitions, device-mapper layers and physical devices separate; summing all layers double-counts. Static serial/model/WWN metadata can be sensitive and must not become default labels. |
| Interfaces × counters/addresses | Bound address/alias expansion and preserve incarnation. No rate history keyed only by mutable display name. |
| Units × state variants × optional properties | Exporter's one-hot state series multiply dimensions; Broker should keep one typed state record. Selected properties cost D-Bus round trips. |
| Chips × sensors × properties | Whitelist types/fields, bound enumeration, disambiguate identities, and do not retain arbitrary raw driver metadata indefinitely. |
| Processes × threads/FDs/smaps | Scans can dominate cheap inventory. Exporter's `processes` collector scans tasks; process-exporter warns thread metrics add overhead [README lines 325–328][pe-groups]. Request selected detail instead. |
| Names/arguments/PIDs as labels | Changing commands and short-lived PIDs create unbounded time-series dimensions. Broker has qualified records, not a reason to collect arguments by default or export a label for every field. |
| Retained samples and source generations | Bound memory by entities and sample count, prune after gaps/removal, and reset on generation change. No persistent metrics daemon, database, or historical backfill is introduced. |

Upstream per-collector duration/success is a useful observability pattern, but Broker diagnostics should also distinguish native time, admitted work, deadline, input/output bytes, field failures, caps and reuse where already instrumented. This is a measurement recommendation, not a request to create a second telemetry server or record every internal event.

## 8. Routing evidence into all ten plans

The [plan index](../plans/README.md#choose-a-bounded-workstream) defines ownership; these rows do not add features to those plans or imply their proposed APIs exist.

| Existing plan | Reusable facts and small consumption path | Boundary retained |
| --- | --- | --- |
| [Package evidence and catalogues](../plans/package-evidence-catalogues.md) | Join already qualified executable/service evidence to package ownership only when a native edge exists; show resource context beside an installed object. | Exporter has no authoritative package inventory, release comparator, ownership graph or repository catalogue. CPU use does not prove which package bytes executed. |
| [Native package transactions](../plans/native-package-transactions.md) | Capacity, pressure and before/after resource samples can support a reviewed operation's evidence envelope. | Free bytes and low pressure neither authorize install/refresh nor prove transaction success, sufficient peak space or rollback. No package manager is invoked. |
| [Filesystem convergence and edits](../plans/filesystem-convergence-edits.md) | Use current mount capacity/status for a separate storage banner and native failure explanation. | Host mount visibility does not grant rooted content access, directory sorting, recursive usage scanning, watch/edit rights or path-based containment. |
| [Host diagnostics, services and logs](../plans/host-diagnostics-services-logs.md) | Primary owner for memory breakdown, PSI, CPU frequency/thermal-limit context, selected process limits/faults and exact service task/restart evidence. | Keep process/service/cgroup scopes distinct. node_exporter is not a structured log reader, per-process profiler or native invocation catalogue. |
| [Storage topology and operations](../plans/storage-topology-operations.md) | Extend same-pass disk counters; later qualify mount/device topology, health and optional MD/Btrfs/ZFS evidence. | Capacity counters are not destructive target identities. No SMART refresh, activation, mount, RAID action or all-layer total is implied. |
| [Network diagnostics and policy](../plans/network-diagnostics-policy.md) | Extend native interface drops/error detail and reset/width evidence; derive SDK rates and later scoped protocol pressure. | Drops do not prove remote loss or firewall cause. No active probing, capture, driver configuration or namespace switch follows from reading counters. |
| [Workloads, images and backups](../plans/workloads-images-backups.md) | Supply same-host capacity/pressure context and later proven workload-to-resource-group relations. | Host metrics and `/proc/cgroups` summary are not per-container/VM inventory, guest metrics, rootless-manager authority, backup progress or restore verification. |
| [Identity and application configuration](../plans/identity-application-configuration.md) | Display qualified service/process/resource context beside a reviewed configuration or schedule. | Service active state is not application-protocol health. Do not add user labels, validators, secret reads, config edits or automatic reloads through collector fields. |
| [Package security and SBOM](../plans/package-security-sbom.md) | Retain source/coverage and resource budget for an explicitly approved assessment; correlate only through actual package evidence. | CPU vulnerability sysfs status is not a package advisory scan. No sensor/error/pressure reading proves a CVE, exploitability, clean scan or remediation. |
| [Agent jobs and evidence](../plans/agent-jobs-evidence.md) | SDK evidence can carry raw readings, interval, source/generation, identity, availability and derivation rule; agents reuse GUI facts. | A collection receipt is not a mutation receipt or causal explanation. Durable retention, fleet scheduling and approvals remain outside transient Broker. |

## 9. Prioritized independently shippable slices

All names in this section describe proposals, not generated APIs. Each slice should migrate affected protobuf/SDK/GUI/agent consumers together and preserve explicit capability/version decisions. Do not ship empty placeholders for unsupported platforms.

| Priority / bounded slice | Concrete cut points and deliverable | SDK, GUI and agent value | Required future acceptance; not run here |
| --- | --- | --- | --- |
| **P0 — Honest existing resource display** | Reuse `Host`, `CPU`, `Filesystem`, `Disk`, `Interface`, and `Process`; document units and per-platform caveats. Keep histories bounded and source-qualified. Do not add collectors for existing values. | Shared unit/unknown handling; correct multicore CPU and reserved-space bars; no fake cache, pressure or GHz. | First/idle/multicore samples; unsupported modes; aggregate sentinel; sparse CPUs; relevant field gaps; unsigned capacity bounds; tiny and wide layouts. |
| **P0 — Availability and sampling evidence** | First extend one resource family with optional counter presence/classified field status and sample-clock domain/time. `broker.proto`, native provider, runtime propagation, SDK validity projection. Resolve disk/network sample timing before strict rates. | All consumers can distinguish zero, denied, unsupported, stale and reset without parsing prose. | Clock steps, suspend semantics, nonadvancing times, source-generation eviction, 32-bit width, dropped samples, partial enumeration versus missing fields, bounded status payloads. |
| **P1 — Memory breakdown without another pass** | `host/memory_other.go` and Linux projection first; selected optional byte gauges from the existing gopsutil read. Add a separately verified Darwin VM_INFO64 slice later, not a fake portable cache field. | Native breakdown inspector and explicitly non-overlapping colorful memory view; agents can separate reclaimable context from pressure. | Native zero versus absent; overlapping categories; bytes/page-size conversion; inconsistent totals; denied fields; no extra sampling or background worker. |
| **P1 — Fixed-file Linux pressure** | Small optional host-pressure provider or projected host extension using only approved PSI resources. Preserve `some/full`, native averages and cumulative time; add selected vmstat facts separately. | Meaningful pressure gauges/history and typed resource-crunch evidence, not a guessed “RAM pressure %.” | Missing/disabled PSI, IRQ-only/full-only constraints, undefined host CPU full, partial resources, µs conversion/overflow, reset, deadline and cap. No trigger writes. |
| **P1 — Disk queue/service counters** | `host/native_linux.go` parser plus optional typed disk fields. Reuse `/proc/diskstats`; preserve supplied-column count and source semantics. | Reusable throughput/IOPS/mean-service helpers after timing fix; queue and weighted-time context for agents. | Older/newer columns, zero operations, device replacement, partitions/layers, units/overflow and unchanged existing bytes/ops behavior. No new device query. |
| **P1 — Interface drops and width** | `linuxnetwork/decode.go` plus optional typed interface drops/source-width evidence. Reuse existing IFLA_STATS64/IFLA_STATS bytes. | Drop/error trend, truthful reset handling, no legacy aggregate mismatch. | Short attributes, 32/64-bit stats, rename/recreate, per-namespace identity, missing stats, counter decrease, no guessed wrap, complete caller migration. |
| **P2 — Optional Linux CPU frequency** | Bounded fixed sysfs whitelist, per-CPU/policy relation and distinct measured/scaling fields. Keep CPU-time pass cheap; request lower-cadence frequency explicitly. | Per-core/policy Hz detail and thermal-limit context without fabricated Darwin/Windows values. | Missing/denied/EAGAIN/`<unknown>`, shared policies, hotplug, partial CPUs, unit conversion, bounded worker/call counts and cancellation ownership. |
| **P2 — Selected service task/restart facts** | Existing service inspection/native D-Bus owner; whitelist `TasksCurrent`, `TasksMax`, `NRestarts`, selected timestamps/type. No new all-row property loop. | Task-limit/restart inspector and exact evidence for agent questions; no new action surface. | Old systemd, property denial, infinity/unset/finite zero, manager replacement, counter reset and unchanged action grants. |
| **P2 — Selected process limits/faults/context switches** | Existing process enrichment path; full `ProcessRef` bracket; fixed procfs files and bounded FD enumeration. | Real per-process resource-limit diagnostics; avoid attributing host file-handle pressure to one process by guesswork. | Exit/PID reuse during detail, denied fields, fd scan caps, unlimited values, no all-process smaps/thread/FD cost. |
| **P3 — Small optional Linux sensor set** | Separate bounded hwmon/thermal provider, typed temperature/RPM/power/alarm fields, source-qualified identity. Energy rate is a later modulus-qualified part of this slice. | Hardware detail and genuine sensor bars where permitted, clear unsupported status elsewhere. | Duplicate chip/sensor labels, hotplug, invalid/denied data, EAGAIN, units, native call limits and retained admission. No Darwin IOHID SPI, SMC, GPU daemon or elevation. |

Priorities prefer **better semantics and existing-read reuse over collector breadth**. Deeper EDAC/storage-health, ethtool/perf, NUMA/slab, full cgroup limits, topology and workload metrics remain separately reviewed domain work. This is scope routing, not a claim that those providers can be enabled safely by importing node_exporter's defaults.

## 10. Current-wave implications and handoff

Two low-cost boundaries were sent to the integration owner during research:

- Existing physical-memory collection discards useful breakdown fields; this wave must not invent btop-style cache/buffer segments from total/available alone.
- Disk/network batches lack native monotonic sample evidence needed for strict reusable rate derivation; wall-clock or independently sampled host time is not an equivalent denominator.

No production changes are included. The only public artifact is this report. Private pinned sources are under `.research/node-exporter/{source,procfs,process-exporter}`. Future implementation owners must run focused deterministic regressions and actual permitted-platform read-only acceptance; **none was run by this research assignment**. No report statement claims improved runtime performance, installed source availability, privileged coverage, or native acceptance.

## Primary-source references

All node_exporter links below use the same pinned revision. Line ranges refer to source files, not rendered page positions.

[ne-revision]: https://github.com/prometheus/node_exporter/commit/8b576ba992d5ccfe0012f889138b9c8a594f91a7
[ne-license]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/LICENSE#L1-L128
[ne-notice]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/NOTICE#L1-L17
[ne-deps]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/go.mod#L5-L31
[ne-purpose]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/README.md#L10-L16
[ne-host-scope]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/README.md#L34-L76
[ne-host-collectors]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/README.md#L137-L180
[ne-optional]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/README.md#L185-L202
[ne-registry]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/collector.go#L46-L136
[ne-concurrency]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/collector.go#L145-L183
[ne-execute]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/collector.go#L158-L198
[ne-self]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/node_exporter.go#L40-L63
[ne-http]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/node_exporter.go#L147-L170
[ne-http-filter]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/node_exporter.go#L106-L114
[ne-cpu]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/cpu_linux.go#L378-L405
[ne-cpu-flags]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/cpu_linux.go#L61-L70
[ne-cpu-resets]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/cpu_linux.go#L411-L497
[ne-cpu-darwin]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/cpu_darwin.go#L17-L118
[ne-frequency]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/cpufreq_linux.go#L14-L134
[ne-frequency-names]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/cpufreq_common.go#L23-L86
[ne-frequency-solaris]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/cpufreq_solaris.go#L14-L36
[ne-memory-common]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/meminfo.go#L14-L55
[ne-memory-linux]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/meminfo_linux.go#L43-L180
[ne-memory-darwin]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/meminfo_darwin.go#L14-L87
[ne-pressure]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/pressure_linux.go#L29-L152
[ne-stat]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/stat_linux.go#L34-L102
[ne-vmstat]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/vmstat_linux.go#L35-L82
[ne-filesystem]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/filesystem_common.go#L94-L237
[ne-filesystem-linux]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/filesystem_linux.go#L35-L197
[ne-filesystem-darwin]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/filesystem_macos.go#L18-L107
[ne-disk]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/diskstats_linux.go#L85-L345
[ne-disk-darwin]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/diskstats_darwin.go#L22-L176
[ne-netdev]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/netdev_common.go#L14-L153
[ne-netdev-linux]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/netdev_linux.go#L28-L138
[ne-netdev-legacy]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/netdev_common.go#L209-L242
[ne-systemd-flags]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/systemd_linux.go#L42-L86
[ne-systemd-properties]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/systemd_linux.go#L272-L397
[ne-systemd-scope]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/systemd_linux.go#L438-L491
[ne-systemd-concurrency]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/systemd_linux.go#L179-L307
[ne-processes]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/processes_linux.go#L32-L185
[ne-filefd]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/filefd_linux.go#L29-L90
[ne-cgroups]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/cgroups_linux.go#L33-L70
[ne-hwmon]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/hwmon_linux.go#L34-L51
[ne-hwmon-read]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/hwmon_linux.go#L70-L106
[ne-hwmon-units]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/hwmon_linux.go#L265-L335
[ne-hwmon-identity]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/hwmon_linux.go#L358-L505
[ne-thermal-zone]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/thermal_zone_linux.go#L42-L114
[ne-rapl]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/rapl_linux.go#L39-L99
[ne-thermal-darwin]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/thermal_darwin.go#L18-L138
[ne-thermal-arm64]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/thermal_darwin_arm64.go#L14-L159
[ne-thermal-amd64]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/thermal_darwin_amd64.go#L14-L22
[ne-edac]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/edac_linux.go#L43-L135
[ne-hung]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/kernel_hung_linux.go#L33-L64
[ne-swap]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/swap_linux.go#L37-L126
[ne-perf]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/perf_linux.go#L35-L181
[ne-drm]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/drm_linux.go#L35-L113
[ne-nvme]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/collector/nvme_linux.go#L29-L132
[ne-rules]: https://github.com/prometheus/node_exporter/blob/8b576ba992d5ccfe0012f889138b9c8a594f91a7/example-rules.yml#L4-L18
[pf-license]: https://github.com/prometheus/procfs/blob/98e16a16034c77c1277b41cc21915b70fa4631bc/proc_psi.go#L1-L12
[pf-psi]: https://github.com/prometheus/procfs/blob/98e16a16034c77c1277b41cc21915b70fa4631bc/proc_psi.go#L16-L67
[pf-frequency]: https://github.com/prometheus/procfs/blob/98e16a16034c77c1277b41cc21915b70fa4631bc/sysfs/system_cpu.go#L206-L319
[pf-rapl]: https://github.com/prometheus/procfs/blob/98e16a16034c77c1277b41cc21915b70fa4631bc/sysfs/class_powercap.go#L28-L94
[kernel-psi]: https://github.com/torvalds/linux/blob/v6.12/Documentation/accounting/psi.rst#L37-L65
[pe-revision]: https://github.com/ncabatoff/process-exporter/commit/e52ab0a1c03d6baf8ed60154c254ecc0008549f3
[pe-license]: https://github.com/ncabatoff/process-exporter/blob/e52ab0a1c03d6baf8ed60154c254ecc0008549f3/LICENSE#L1-L21
[pe-identity]: https://github.com/ncabatoff/process-exporter/blob/e52ab0a1c03d6baf8ed60154c254ecc0008549f3/proc/read.go#L18-L25
[pe-read]: https://github.com/ncabatoff/process-exporter/blob/e52ab0a1c03d6baf8ed60154c254ecc0008549f3/proc/read.go#L407-L528
[pe-groups]: https://github.com/ncabatoff/process-exporter/blob/e52ab0a1c03d6baf8ed60154c254ecc0008549f3/README.md#L216-L343
[pe-cardinality]: https://github.com/ncabatoff/process-exporter/blob/e52ab0a1c03d6baf8ed60154c254ecc0008549f3/README.md#L106-L122
[pe-io]: https://github.com/ncabatoff/process-exporter/blob/e52ab0a1c03d6baf8ed60154c254ecc0008549f3/README.md#L235-L250
[pe-accumulation]: https://github.com/ncabatoff/process-exporter/blob/e52ab0a1c03d6baf8ed60154c254ecc0008549f3/proc/grouper.go#L97-L101
