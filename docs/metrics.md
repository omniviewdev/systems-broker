# Native host and process metrics

`internal/platform/host.New()` returns three `extension.Probe` values: `host.metrics`, `host.filesystems`, and `host.disks`. Each produces a typed, immutable snapshot. The runtime owns GET selection, pagination, shared sampling, and watch differences. These probes neither execute commands nor provide mutations, history storage, or native event subscriptions.

The implementations target Linux, macOS, and Windows. Native runtime tests are opt-in; the existence of an implementation or a successful cross-compilation is not evidence of runtime support. No platform runtime verification is claimed by this document.

## Identity and time

Every batch contains a native source description, wall-clock observation time, and collection start/end wall-clock timestamps. Missing identity fields set `metadata.partial` and explain the missing source. Host IDs identify the native machine installation or hardware identity, not a globally unique cloud resource; cloned installations can share IDs.

Linux reads the machine ID from `/etc/machine-id` or `/var/lib/dbus/machine-id`, the boot ID from `/proc/sys/kernel/random/boot_id`, and the current mount namespace link from `/proc/self/ns/mnt`. It never substitutes a boot ID for a machine ID. macOS uses libc `gethostuuid`, `kern.bootsessionuuid`, and namespace `host`. Windows reads `MachineGuid` without writing the registry, queries the native boot UUID, and reports `windows:silo:<id>` from process membership information. Older Windows kernels use native job silo information; a successful native job-membership query can prove the process belongs to the root silo. Unresolved silo identity remains absent rather than assuming the host silo. UUID strings use lowercase hex without braces.

`host.boot_unix_nano` is native boot wall-clock time. `host.monotonic_ns` comes from Linux/macOS `clock_gettime(CLOCK_MONOTONIC)` or Windows `GetTickCount64`, converted to nanoseconds. The Windows clock has millisecond resolution. Suspend behavior differs between operating systems. The monotonic value is not a Unix timestamp, is not process uptime, and must not be compared across boots or machines. Wall-clock timestamps may move backward after clock adjustments.

## Host and CPU fields

`host.metrics` returns one record with ID `host`. OS and architecture are Go's operating-system and architecture identifiers. Kernel release uses `uname`, `sysctl`, or `RtlGetVersion`. Memory and swap quantities use bytes. Physical memory available is the native estimate of memory available for allocation, including reclaimable memory when the OS exposes it; it is not necessarily the free-page count.

Linux reads physical memory and swap from `/proc/meminfo`. `MemAvailable` is the kernel estimate; if absent, the broker does not substitute `MemFree`. macOS physical memory uses Mach, `host_page_size`, and `hw.memsize`; available memory includes native free and inactive pages. Windows physical memory uses its native memory-status API. Windows swap fields sum native pagefile allocation and use, not commit limits. No swap/pagefiles is a valid zero; a failed read receives an explicit limitation. Optional load averages come from native Linux/macOS sources. Windows has no native Unix load average, so those fields remain absent.

The CPU list contains an aggregate entry with index `4294967295` (`host.AggregateCPUIndex`) and native per-logical-CPU entries. Native indices may be sparse. `logical_cpus` counts the observed per-CPU entries, not physical cores, and is a lower bound after a capped or incomplete scan. The current schema represents logical CPU indices, not sockets, NUMA nodes, physical cores, frequencies, or full hardware topology. This limitation is reported explicitly.

CPU fields are cumulative nanoseconds, not utilization percentages. A client derives utilization from deltas; aggregate counters can advance faster than wall time. Native tick and 100-nanosecond counters do not have nanosecond measurement resolution. Invalid or overflowing counters are omitted with a limitation. Linux reads aggregate and per-CPU counters from one bounded `/proc/stat` pass and converts them using native `USER_HZ`. Linux user and nice already include guest execution. I/O wait and stolen time are separate buckets, and Linux I/O wait can decrease independently of other counters.

macOS uses typed-pointer Mach CPU accounting. Native output buffers remain GC-visible through calls, and Mach-owned per-CPU buffers are released using the returned 32-bit-element count converted to bytes. Native tick counters may wrap. macOS iowait, irq, softirq, and steal are unavailable in this API and stay zero with an explicit limitation. Windows uses native system/per-CPU accounting through gopsutil; system time excludes idle but includes interrupt work. Windows nice, iowait, steal, and separate irq/softirq fields are unavailable. Windows processor-group and OS restrictions may limit visible CPU accounting; consumers must not assume all groups are represented. A counter decrease can indicate wrap, reset, a new boot, or changed visibility; it is not negative utilization.

## Linux memory detail, reclaim, pressure and clock

On Linux `host.metrics` also carries these optional sections. Each value is absent, never zero, when the kernel does not print it or its line is malformed or repeated.

- `memory_detail` comes from the same `/proc/meminfo` pass as total and available memory: free, buffers, cached, swap cache, dirty, writeback, anonymous, mapped, shmem, reclaimable and unreclaimable slab, kernel stacks, page tables, unevictable, `CommitLimit`, `Committed_AS`, transparent huge pages, and the default-size huge page pool. Sizes are bytes; `huge_pages_*` are page counts and `huge_page_size_bytes` is their size. `Committed_AS` above `CommitLimit` is normal unless overcommit mode 2 is set.
- `vmstat` holds cumulative `/proc/vmstat` counters since boot: OOM kills, major faults, pages scanned and reclaimed by kswapd and by direct reclaim, allocation stalls (the `allocstall_*` zones summed) and working-set refaults. Page counts use `page_size_bytes`. `swap_in_bytes` and `swap_out_bytes` come from the same read.
- `memory_pressure`, `io_pressure` and `irq_pressure` are host PSI files with both averages and the cumulative `total_us`. The IRQ file exists from Linux 5.18 with IRQ time accounting and has only the full line. A kernel without PSI, or booted with `psi=0`, leaves them absent. `memory_some_stall_us` and `memory_full_stall_us` are now taken from the same memory PSI read.
- `clock` comes from `clock_adjtime(CLOCK_REALTIME)` with no mode bits, which the kernel treats as a pure read without privilege. `synchronized` is false when the kernel state is `TIME_ERROR` or `STA_UNSYNC` is set. The offset, maximum and estimated error are what the time daemon last handed the kernel; the kernel grows the maximum error by 500 ppm until the daemon updates it and marks the clock unsynchronized at 16 s. A seccomp filter that refuses the call leaves `clock` absent.

Rates belong to the SDK: `observation.ReadNodeHealth` takes one fresh cut of each node health probe and `observation.NodeHealthDelta` derives swap, fault, scan, reclaim and stall rates, OOM kill deltas, disk queue depth, discard and flush rates and times, interface error and carrier deltas, and the ZFS cache hit ratio. A counter that decreased, another boot or instance, or collection windows longer than 10% of the interval give no value.

## Filesystems

Filesystem quantities use bytes and inode counts. `free_bytes` includes space reserved from ordinary users; `available_bytes` preserves the native caller-available value separately. A filesystem record describes a mount, not physical disk topology. Bind mounts and multiple mounts of one filesystem remain separate records.

Linux reads the complete bounded `/proc/self/mountinfo` table before querying usage. Covered mounts, ambiguous mount stacks, unknown filesystems and paths requiring traversal through nonlocal mounts retain their identities without usage statistics. For a known local mount, the broker pins the path and verifies its mount ID and device number before reading capacity. Capacity uses the filesystem fragment size, not the preferred I/O block size. Limits and failed queries leave capacity and inodes unavailable without removing mount records. No claim makes every local kernel call interruptible.

macOS uses `getfsstat(MNT_NOWAIT)` for mount identity and cached capacity/inode statistics. It never requests a blocking refresh of remote mount statistics. The batch reports that cached statistics have mount-dependent freshness. Native mount-buffer allocation is capped at 16 MiB.

Windows enumerates volume GUIDs and their drive-letter or directory mount paths. It queries capacity only for fixed or RAM-backed volumes and never stats mapped network drives. Record identity combines volume GUID and mount path. Inode fields are unavailable and remain zero with a limitation. A volume without an assigned mount path uses its native volume GUID path. Mount-path buffers are bounded; insufficient buffers report incomplete visibility.

The schema does not provide optional scalar capacity, inode, CPU, or disk-counter fields. Consumers must inspect batch limitations before interpreting zero as a measured zero. `metadata.partial`, `sync_state=PARTIAL`, and bounded limitation messages distinguish unavailable fields from complete measurements; no synthetic values replace missing telemetry. Host snapshots set optional `metadata.enumeration_complete=true` when the record scan is complete, even with field caveats. Caps, malformed records, and omitted native entries set it to false. Complete scans can therefore delete removed records during watches without field limitations retaining stale disks or mounts.

## Optional device descriptions

Counter reads do not require or implicitly request device descriptions. On Linux and Darwin, launch the broker with `--allow-device-details` and request a bare `LIST` on `host.disk-details` or `network.interface-details`. These typed records describe the target, not the client machine. Fetch details less often than counters, and discard them when the target, broker instance or observed device identity changes. Missing details do not invalidate measured rates.

Disk descriptions report verified location, medium and virtual-device evidence. Linux joins mounted filesystems by native major/minor numbers to whole block devices or their sysfs partitions. A virtio queue's rotational flag does not identify the backing medium. Darwin walks IOKit provider relationships, including APFS snapshots, and uses cached `getfsstat(MNT_NOWAIT)` capacity. Neither platform attaches an unverified mount by matching its name. Capacity describes the mounted filesystem, not its disk, and must not be summed across volumes. The reply grants no filesystem browsing authority.

Interface classes are fixed categories, not descriptions parsed from adapter names. A consumer can display a generic network icon when the target cannot verify a specialized category. The detail probes do not return user-assigned network names, SSIDs, hardware addresses or serial numbers. A remote client must not substitute metadata collected on the viewing machine.

## Disk counters

Disk records contain cumulative bytes, read/write operation counts, and `io_time_ms` in milliseconds. They do not describe complete physical storage topology. Disk identities and counters can reset or be reused across device removal and boot changes.

Linux parses bounded `/proc/diskstats` records, including both devices and partitions exposed by the kernel. Native sector counters always use 512-byte accounting sectors, regardless of device sector size. `io_time_ms` is the kernel's device I/O busy-time field. The separate read/write request times come from native millisecond counters. `in_flight` is the number of I/Os in progress at capture, not an interval average. Summing parent devices and their partitions double-counts traffic.

macOS traverses IOKit media with a bounded iterator, selects whole media backed by `IOBlockStorageDriver`, and reads BSD names plus native statistics. The per-direction `Total Time` fields measure elapsed time at that driver, not physical medium latency or Linux block-request time. `io_time_ms` sums those times; overlapping work means it is not Linux-style busy time. This provider does not report an in-flight gauge.

Windows reads cumulative raw `PhysicalDisk(*)` counters through native PDH queries, using English counter paths that PDH localizes. It validates the provider's counter types before interpreting `FirstValue` as cumulative read/write bytes or operation counts; it does not emit formatted per-second rates. Physical disk numbers determine stable `PhysicalDriveN` identities independently of drive letters, and `_Total` is excluded. Queries and buffers are bounded and query handles are closed. The collector does not issue `IOCTL_DISK_PERFORMANCE`, enable counters, modify registry settings, or escalate access. Missing providers and denied access return actual native failures. Missing or invalid per-disk counters omit that disk and mark enumeration incomplete rather than inventing zeros. Operation counts are native 32-bit values and can wrap. `io_time_ms` is unavailable from these counters and remains zero with an explicit limitation.

Linux disk records also carry `major` and `minor`, merged reads and writes, the weighted I/O time (`weighted_io_time_ns`, time in queue summed over requests; its delta over the interval is the average queue depth), discard counters from Linux 4.18 and flush counters from Linux 5.5. An older kernel prints fewer fields; the missing counters stay absent.

For each direction, mean request time is the change in cumulative request time divided by the change in completed operations over two comparable observations. No completions means no reading, not a reading of zero. Do not compare or combine means from different timing sources.

## Native dependency boundary

Linux reads native kernel files, sysfs and system calls without invoking utilities. Selected gopsutil paths provide Windows CPU and memory accounting and macOS swap and load averages. macOS CPU and physical-memory collection uses direct typed-pointer Mach bindings. The collector does not call gopsutil host-information methods, macOS host ID or platform-version helpers, or Windows load averaging. Those dependency paths can execute utilities or create background sampling state.

The collector does not import gopsutil's disk package. Its Windows package initializer attempts to enable disk-performance counters through a registry write, which conflicts with read-only telemetry. Its macOS mount enumeration uses `MNT_WAIT`, which can block on remote mounts. Direct native implementations avoid both behaviors. macOS uses the existing purego dependency for fixed system-library symbols; no user-controlled library paths or symbols are accepted.

## Bounds and cancellation

Every collection has a maximum two-second budget and respects an earlier caller deadline. Returned scans contain at most 65,536 records; CPU lists reserve one entry for the aggregate. Linux CPU/mount/disk reads have a 16 MiB byte cap, and individual scanner tokens are bounded. Windows pagefile, PDH information, and PDH raw-array buffers cap at 16 MiB; mount-path buffers have fixed bounds. PDH arrays allow one additional `_Total` instance, which never becomes a disk record. IOKit traversal caps at 65,536 native entries. Cap hits and malformed native records report partial visibility or an explicit resource failure rather than silently dropping data.

Many native APIs cannot cancel an in-progress kernel call. A shared gate permits only one worker per probe kind across all constructor calls. The caller returns on cancellation/deadline while any stuck worker retains its gate until the native operation finishes. Further requests for that kind receive `RESOURCE_EXHAUSTED`; they cannot accumulate blocked workers. Workers check cancellation between native calls and scan entries. At most three native host workers can remain blocked. Limitation lists cap at sixteen entries, with bounded message lengths and an explicit overflow notice.

The shared worker gates are the only mutable host-collector coordination state. Tests that occupy these gates and native integration tests run serially; isolated conversion and parser tests run in parallel. Native library, registry, volume-enumeration, Mach allocation/port, and PDH query cleanup failures are checked and reported rather than ignored. The Windows legacy job-query output buffer is pinned across its `uintptr` wrapper and lazy symbol lookup. Direct PDH calls convert pointers at `LazyProc.Call`, whose `uintptrescapes` contract preserves those arguments through native execution. Signed native clock components and boot times are range-checked before conversion to nanoseconds. Optional load averages retain presence semantics: unavailable values remain absent, not present with a synthetic zero.

## Tests and benchmarks

Deterministic tests cover nanosecond and byte conversions, invalid/overflowing native values, sparse CPU indices, aggregate/guest semantics, Mach counter order, mount escaping, covered mounts and remote ancestors, read-only option semantics, Linux disk-sector units, Windows pagefile chains, cumulative PDH raw values and disk identities, malformed native names, field-versus-enumeration completeness, cancellation, descriptor isolation, and shared gate limits. Fuzz targets cover CPU names/ticks, mount records, disk records, and Windows pagefile offsets. Benchmarks cover CPU conversion and native record parsing.

Set `SYSTEMS_BROKER_HOST_INTEGRATION=1` to opt into `TestHostIntegration`, which reads real facilities on the current host. It checks native metadata, identities, typed records, resource caps, and partial-result reporting. It allows empty disk snapshots on diskless or restricted systems. Run native Windows parser/layout tests on Windows; cross-compiling does not execute them. Integration and benchmark execution remain the integration owner's responsibility.

## Linux process CPU and lifetime

Linux `processes` rows describe the broker's verified procfs PID-numbering view. A task need not permit cross-user access to its namespace links to appear in the list. The creation token is the native `/proc/PID/stat` start tick, which can be zero for tasks that start in the first tick after boot. A reparented process keeps its identity; its parent reference is absent if no stable parent was verified. Selected reads and signals still require their own grants and native permissions.

Process CPU times use `USER_HZ`, and RSS counts native pages converted to bytes. A requested `cpu_cores` rate compares two monotonic observations of the same lifetime. The first sample and a gap longer than 30 seconds have no rate. Unchanged counters over a valid interval report measured zero.

## Portable process CPU and memory

The Darwin and Windows `processes` probe exposes optional cumulative `cpu_user_ns` and `cpu_system_ns`, byte-valued `rss_bytes` and `virtual_bytes`, and a thread count when the native API supplies them. Unknown values remain absent; an actual native zero remains present. These process fields are separate from the host CPU counters described above.

Select `cpu_cores` (or `process.cpu_cores`) to request a sampled rate. The broker divides the sum of the separate cumulative user/system deltas by monotonic elapsed nanoseconds. `1.0` means one logical CPU fully occupied; consumers display `100 * cpu_cores` percent. Multithreaded processes may exceed `1.0`; the broker neither divides by host CPU count nor clamps to one core. User/system counters are subtracted separately before floating conversion, so summing two `uint64` counters cannot wrap.

### Sampling identity, time, and bounds

Rate state belongs to one probe instance, not a package global or a client-side collector. Every baseline is qualified by native source, host ID, boot ID, namespace, PID, and native creation token. Incomplete or inconsistent lifetime identity cannot produce a rate. Darwin records the monotonic instant immediately after each task-metric read, before optional arguments/path work; Windows records one instant after its native system-process accounting query. These are native read-completion timestamps, not exact scheduler event times. Wall-clock metadata and process start wall time never supply the rate denominator.

The first sample has no rate. Missing counters, an omitted process, PID reuse, a changed identity/source, counter decreases, failed/cancelled rate collection, nonadvancing or reversed clocks, and intervals longer than 30 seconds cannot produce an interpolated rate. A discontinuity requires a new usable baseline. Unchanged known counters over a valid interval produce known `0.0`, not unknown. A request without `cpu_cores` emits no rate and does not modify the compatible rate history. Selected detail inspection, including a failed detail read, therefore cannot erase an active watch's baseline; the next rate still covers consecutive rate-bearing native observations.

Native sampling precedes request ID/PID/state/namespace filtering, so changing a consumer filter cannot accidentally compare only previously displayed rows. Only the latest and scratch sample maps are retained, each capped at 65,536 process lifetimes and reused between scans. Missing lifetimes are pruned even when enumeration is partial; conservative loss of a baseline is preferable to bridging a visibility gap. Returned CPU values use one owned backing array per batch, not pointers into mutable retained history. The native collector's fixed source identity is part of each key.

One process collection is admitted per probe instance. Overlapping callers receive `RESOURCE_EXHAUSTED`, rather than queuing or racing histories. Admission remains held until the native call actually returns, even if its context has already expired. A native process snapshot has the existing ten-second collection budget and earlier caller deadlines; an in-progress kernel call may not be interruptible. This gate is probe-owned, not a machine-wide lock across separately constructed probes.

### Darwin units, ABI, and visibility

The public [`proc_taskinfo` ABI](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/bsd/sys/proc_info.h) is 96 bytes on amd64/arm64: six `uint64_t` fields followed by twelve `int32_t` fields. Total-user time starts at byte 16; thread count starts at byte 84. The existing binding uses this layout. The total counters include terminated-thread CPU; the separate `pti_threads_*` counters cover existing threads only and are not added again.

XNU [`fill_taskprocinfo`](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/osfmk/kern/bsd_kern.c#L1105-L1114) copies `recount_times_mach` into `pti_total_user`/`pti_total_system`; [`recount.h`](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/osfmk/kern/recount.h#L135-L137) explicitly calls these Mach timebase units, not universally nanoseconds. The broker preserves overflow-checked 128-bit multiply/divide conversion through the kernel's hardware frequency: `ticks * 1_000_000_000 / hw.tbfrequency`. [`kern_mib.c`](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/bsd/kern/kern_mib.c) exposes that name as a 64-bit quad directly from `gPEClockFrequencyInfo.timebase_frequency_hz`; the old numeric compatibility sysctl is a different, integer ABI. [`arm/rtclock.c`](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/osfmk/arm/rtclock.c) derives the corresponding rational Mach timebase. For example, three 24 MHz ticks become 125 ns, not 123 ns from a prematurely truncated ratio.

The kernel hardware scale is intentionally not replaced with a translated caller's `mach_timebase_info`, whose clock view need not describe native task-accounting counters. Native arm64, native Intel, and an amd64 broker executing under an already-available Rosetta translator require separate runtime evidence. The implementation and deterministic ABI/unit tests alone do not claim all three have run.

The inspected [btop OSX collector, revision `5d03929a45e0720a4c8e2d189360ff1eb9ce1731`](https://github.com/aristocratos/btop/blob/5d03929a45e0720a4c8e2d189360ff1eb9ce1731/src/osx/btop_collect.cpp), also uses `PROC_PIDTASKINFO`, `pti_resident_size`, and total user/system deltas. It stores `mach_timebase_info.numer / denom` before applying the multiplier and uses host CPU tick differences for its rate denominator. Neither that integer truncation, its default timing scale after failure, nor resetting unreadable memory to zero is copied here.

Task-metric access is narrower than process enumeration. XNU [`proc_info.c`](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/bsd/kern/proc_info.c) keeps `PROC_PIDTASKINFO`/`PROC_PIDTASKALLINFO` behind its same-user check plus MAC policy. Different-UID access needs a native privilege the broker does not acquire; protected processes and disappearing tasks can remain inaccessible even when their list rows are visible. An unreadable task keeps its qualified process row with absent CPU/RSS/thread values and an explicit limitation. No elevation, shell fallback, task-port entitlement, or protected-process coverage is promised.

An unavailable CPU timebase no longer discards an otherwise available process snapshot: successful native task reads still expose RSS, virtual size, and thread count, while CPU counters/rates remain absent with a limitation. `pti_resident_size` is resident memory in bytes, not virtual size, peak RSS, or Activity Monitor's physical-footprint accounting. Public [`rusage_info_v0` and later](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/bsd/sys/resource.h) distinguish `ri_resident_size` from `ri_phys_footprint`; [`fill_task_rusage`](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/osfmk/kern/bsd_kern.c#L1246-L1274) reads resident size from the same `phys_mem` ledger as task info. `proc_pid_rusage` also uses the same-user/MAC gate, so substituting it does not bypass unavailable RSS. No new footprint field or privilege fallback is introduced.

### Windows scope

Windows native cumulative units remain unchanged: `SystemProcessInformation` user/kernel counters are 100-nanosecond units converted with the existing signed/overflow checks. Working-set bytes remain the native RSS-like quantity; optional CPU/memory presence is preserved. The common rate sampler now consumes those counters without altering them. Deterministic provider tests cover that common path, but this change claims no new native Windows runtime acceptance.

### Process regression and native fixture instructions

Deterministic provider fixtures exercise the actual `Collect` path with a controlled monotonic clock, native-read versus enrichment timing, first/idle/multicore samples, independent user/system resets, missing counters, all lifetime identity dimensions, source changes, repeated/reversed clocks, stale gaps, cancellation with overlapping admission, filtering, pruning, immutable snapshots, and the 65,536-entry bound. Counter-sum overflow, the Darwin quad ABI, fractional timebase conversion, and memory availability without CPU frequency have direct regressions.

The integration owner can run the focused process regressions:

```sh
go test ./internal/platform/portable -run 'Test(PortableProcessCPU|DarwinPublicNativeABILayouts|DarwinCPUFrequencyConversion|DarwinProcessMetricAvailability|DarwinProcessMemorySurvivesUnavailableCPUTimebase|DarwinTimeFrequencyValidatesPublicQuadABI)' -count=1
```

On the actual Darwin host, opt into the native fixture:

```sh
BROKER_NATIVE_CONFORMANCE=1 go test ./internal/platform/portable -run 'Test(DarwinNativeProcessCPUAndRSS|NativeProcessConformance)$' -count=1
```

`TestDarwinNativeProcessCPUAndRSS` uses the actual provider for its own lifetime, requests `cpu_cores`, verifies the first rate is absent, touches a 32 MiB allocation, and runs a CPU-bound loop for 250 ms. It compares converted task CPU deltas with public `getrusage(RUSAGE_SELF)` timeval CPU accounting, then requires a positive finite provider rate and known nonzero RSS. The comparison allows bounded call overhead and does not require an unrealistically exact scheduler percentage. It does not inspect or mutate another process.

For sustained console proof, keep a disposable same-user fixture alive with one CPU-bound thread, then two CPU-bound threads, and a retained/touched allocation. Watch the same process lifetime at a fixed cadence for at least three samples. Expect the initial CPU gap, then useful CPU values; on a host with execution capacity, two busy threads may exceed 100%. Pause the workload and check that CPU falls toward idle without turning missing readings into zero. Grow the touched allocation and check known RSS rather than demanding equality with Activity Monitor's Memory figure. Stop/restart the fixture and confirm a fresh lifetime starts with unknown CPU. Record architecture, native/translated execution, sampling interval, and permission limitations separately. Keep native process names, IDs, and screenshots/logs private; this document records methodology, not new runtime acceptance.

## Linux resource groups

The `resource-groups` probe returns one `ResourceGroup` record per cgroup v2 directory below the selected roots. Selection, bounds and the field projection are described in [Probes and runtime](probes.md#resource-groups).

### Identity and lifetimes

`ResourceGroupRef` holds host ID, boot ID, the broker's cgroup namespace link (`cgroup:[inode]`), the path relative to the mounted cgroup2 root (`"."` is the root), and `object_id`. The object ID is the kernfs node ID that `name_to_handle_at` returns for the held group directory; it is the cgroup ID that BPF and systemd report and is not reused within one boot. The record ID hashes host, boot, namespace and object ID. A group removed and recreated under the same path is a new record: a watch reports a deletion and a creation, never an update, and counter baselines never cross the two lifetimes. The path is a display label and is not an identity. `parent` names the containing group; it is absent for the hierarchy root.

Each group directory is opened with `openat2` below its held parent, without symlinks, magic links or mount crossings, and is held while its files are read. Every file is opened relative to that held descriptor, so a group replaced during a read cannot contribute the replacement's values. When a read fails because a file is absent, the broker checks afterwards that the held group still exists. A group removed at any point during its read produces no record, not a record of zeros; the batch counts it as removed. A selected root that is absent is reported and leaves enumeration complete.

### Field states

Every section of values has a `ResourceGroupFieldStatus`. Values are present only with `OK`; every other state leaves them absent:

| State | Meaning |
|---|---|
| `UNSPECIFIED` | The field projection did not request the section. |
| `CONTROLLER_DISABLED` | The file or key is absent and the group's `cgroup.controllers` does not list the controller. |
| `PRESSURE_DISABLED` | `cgroup.pressure` is `0` for the group, or the kernel exposes no `/proc/pressure` (booted with `psi=0` or built without PSI). |
| `MISSING` | The controller is enabled but the kernel exposes no such file or key, for example `memory.peak` on older kernels or limits on the hierarchy root. |
| `PERMISSION_DENIED` | The broker may not read the file. |
| `MALFORMED` | The content does not match the kernel format; no value from the file is used. |
| `FAILED` | Another native failure or a read bound. |

`PERMISSION_DENIED`, `MALFORMED` and `FAILED` mark the batch partial. Disabled controllers, disabled pressure and missing files are complete observations of the group and do not.

A `ResourceGroupLimit` (`cpu.max` quota, `memory.min`, `memory.low`, `memory.high`, `memory.max`, `memory.swap.max`, `pids.max`) has `unlimited=true` and no value when the kernel reports `max`. A finite zero is a present zero. An unavailable limit has neither.

### Units and semantics

- `cpu`: `usage_usec`, `user_usec`, `system_usec` from `cpu.stat` are cumulative microseconds for the group and its descendants. `nr_periods`, `nr_throttled` and `throttled_usec` exist only while the cpu controller is enabled and describe the group's own `cpu.max`. `throttled_usec` sums the throttled time of each CPU's run queue, so it grows faster than wall time when the group runs on several CPUs; `nr_bursts` and `burst_usec` are absent on kernels without CPU burst. `max` and `period_usec` come from `cpu.max` in microseconds.
- `memory`: `memory.current` and `memory.peak` are bytes; the broker never writes `memory.peak`. `memory.stat` exposes selected byte gauges and the cumulative `pgfault`, `pgmajfault` and `workingset_refault_*` counts. A key absent on the running kernel stays absent. `memory.events` counters are hierarchical.
- `swap`: `memory.swap.current`, `memory.swap.peak` and `memory.swap.max` in bytes. Without swap accounting these files are `MISSING`.
- `pids`: `pids.current` and `pids.peak` are task counts; `events_max` counts fork failures at the limit.
- `io`: one row per `MAJ:MIN` in ascending order with cumulative bytes and operations: block I/O submitted by the group's own tasks. A client must label it so, for example "block I/O submitted by this group", and never as the group's storage traffic. It excludes I/O that kernel threads submit for the group, such as ZFS transaction-group writes, kernel RBD and writeback the kernel charges elsewhere, and network storage such as NFS and librbd. A container on ZFS therefore shows no writes while it writes. No cheap and certain fact in the cgroup tree tells which storage a group uses: a group's processes can write to several filesystems in other mount namespaces, so the broker does not guess. The kernel prints a device without counters when the group did no reads or writes on it; such a row carries no value and is omitted, so a missing row means no accounted block I/O on that device. Rows are never summed: device mapper, LVM, MD and loop devices account the same I/O as the devices below them, so a sum counts it more than once. Unknown keys such as `io.cost` statistics are ignored.
- `pressure`: `cpu.pressure`, `memory.pressure` and `io.pressure` reuse `Pressure`; averages are percentages and `total_us` is cumulative stall time in microseconds. The hierarchy root (object ID 1) has no CPU `full` line, because system-wide CPU `full` is undefined.

### Rates

`pkg/observation.ReadResourceGroups` takes the first snapshot of a fresh watch, so one sample comes from one native collection with its broker monotonic capture window. `ResourceGroupRates(previous, current, cadence)` derives CPU cores, throttled run-queue seconds per second (summed over CPUs, so it can exceed 1; measured 3.7 with a two-CPU quota and six busy threads), the throttled period ratio from 0 to 1, fault and I/O rates, event deltas and pressure stall fractions. Each group carries `read_start_monotonic_ns` and `read_end_monotonic_ns`: `CLOCK_MONOTONIC` of the host boot directly before its first and directly after its last counter read, present whenever a counter section is requested. Rates use only the group's own windows: the interval runs between the midpoints of the group's two windows, and because each counter was read at an unknown instant inside its window, the interval is off by at most half the sum of the two window lengths (`ElapsedError`). A value exists only when both samples come from the same broker instance, host, boot and cgroup namespace, hold the same object ID and read window, both statuses are `OK`, the counter did not decrease, the interval is positive and no longer than three cadences (at least five seconds), and the error bound is at most 10% of the interval. Each group is judged alone, so a collection that a busy host spreads over a large part of the interval still gives every quickly read group its rate, and one slowly read group loses only its own. The batch capture window is not used for rates; the time of the whole collection no longer bounds any error. The first sample, a replaced group, a reset and a gap produce no value. Unchanged counters over a valid interval are a known zero.

### Bounds and cost

A collection reads at most `max_groups` groups (4096), one million directory entries, 64 KiB per file, 256 `io.stat` rows per group and 64 MiB in total. Reaching the group or entry bound leaves `enumeration_complete=false` and keeps unseen earlier records in a watch. The limitation `roots not fully read` names every root whose subtree was cut. Groups are visited in byte order of their names, so with a broad root such as `lxc` and a large depth one guest's many groups can push sibling guests out; select one root for each guest (for example `lxc/101` or `qemu.slice/100.scope`) with a depth of at most 1. A file, row or byte bound marks the affected fields `FAILED` and the batch partial. The collection honors the request deadline between groups. A group with every field costs about 25 small kernel files. Reading `memory.stat`, `cpu.stat` and `io.stat` flushes kernel statistics, so sample large trees less often.

## Selected Linux process namespaces and descriptors

Linux `ProcessDetail.namespaces` adds, for the verified lifetime only: `nested_pids` from `/proc/PID/status` `NSpid` (the broker's PID namespace first, the innermost last), one entry for each of the `cgroup`, `ipc`, `mnt`, `net`, `pid`, `time`, `user` and `uts` namespaces with its nsfs inode from `/proc/PID/ns`, and the `uid_map` and `gid_map` ranges, whose outside IDs are in the broker's user namespace. Namespace links need ptrace read access and are `PERMISSION_DENIED` without it; a namespace type the kernel lacks is `UNSUPPORTED`. An empty map with `OK` is a user namespace whose map is not written yet. Denied and failed namespace reads mark the detail partial; unsupported types do not.

Linux `ProcessFile` rows in the `FILES` inventory section add `device_major`/`device_minor` for block and character devices and `filesystem_device_major`/`filesystem_device_minor` for every inode the broker stats through the descriptor itself, never through the observed path. `anon_inode_type` names anonymous inodes such as `eventfd` or `kvm-vm`, and `tun_interface` is the interface from the fdinfo `iff` line of an attached TUN or TAP descriptor. The capability declarations are `process.namespaces` and `process.fd-devices`.

## Linux ZFS cache and pools

`host.zfs` reads `/proc/spl/kstat/zfs`, which the zfs module computes from memory. It runs no `zpool` or `zfs` command and opens no `/dev/zfs` ioctl; pool configuration and the device tree belong to the Proxmox API. Without the module the probe returns `NOT_FOUND` and its capability is `CAP_API_MISSING`.

- Record `zfs-arc` (`ZfsArc`) holds `arcstats`: size, target, minimum and maximum, data and metadata size, hits and misses (demand and prefetch, data and metadata), second-level cache size and hits, memory throttles, OpenZFS's own available-memory figure (signed) and `arc_no_grow`, plus `evictable_bytes`, the MRU and MFU evictable lists the kernel shrinker counts as clean, `zfs_arc_pc_percent` and the module version. Sizes are bytes; counters run since module load. A repeated or malformed line leaves only that value absent.
- The cache lives outside the page cache, so `MemAvailable` does not count it. `observation.ZfsArcReclaimableBytes` follows OpenZFS `arc_evictable_memory()`: the clean part, but never below `max(c_min, page cache share)`. `observation.AvailableMemoryWithZfsArcBytes` adds it to available memory.
- One record per imported pool (`ZfsPool`) holds the name and the state from `/proc/spl/kstat/zfs/<pool>/state`, which OpenZFS documents as a lock-free read. A state word the broker does not know keeps its text with an unspecified state; any other text is dropped and reported. The record ID is `zfs-pool/<name>/<guid>` when the pool's `guid` kstat exists (OpenZFS 2.2 and later), so a destroyed and recreated pool of the same name is a new record; older modules give `zfs-pool/<name>`. Internal `$import` pools are skipped. `brokerctl host zfs` prints one row per record.

## Linux hwmon sensors

`host.sensors` reads temperature, fan, voltage, power and current channels from `/sys/class/hwmon` with label, limits (min, max, critical low, critical, emergency), alarm flags and fault. Values are in °C, RPM, V, W and A. The record ID is `sensor/<chip>@<device path>/<kind><channel>`: the device path is the chip's sysfs device below `/sys/devices`, cut at the nearest bus device (PCI, platform, I2C, ACPI), so it does not use `hwmonN` or class numbers such as `nvme0` that depend on probe order. Chips without a bus device, or two chips with the same name and device, are marked `persistent_identity=false`; the second gets `#2`.

A sysfs read runs the driver. coretemp and k10temp read processor registers; Super-I/O and I2C chips run an LPC or SMBus transaction; ACPI zones run firmware; nvme sends an admin command (a SMART log or a feature read) per value; drivetemp sends ATA SMART commands with a 10 s timeout and five retries and spins up a disk in standby. `access` names the class. The broker never reads drivetemp values (`NOT_READ_WAKES_DEVICE`) and reports only its cached limits.

Each chip is read by its own worker; all chips share a 1 s bound. A chip that does not answer is reported with its last known channels and `TIMED_OUT`, without values. Its worker keeps the chip until the read returns, so the next collection reports `BUSY` instead of starting a second reader. A chip that never answered has unknown channels, which marks the scan incomplete rather than empty. Read errors give `PERMISSION_DENIED` or `UNAVAILABLE` (EIO, ENODATA, EAGAIN), text that is not an integer gives `MALFORMED`, and a channel with limits but no value file gives `NO_VALUE`. Bounds: 256 chips, 4096 attributes and 256 channels per chip, 64 bytes per file. `brokerctl host sensors` prints one row per channel, with driver text quoted.
