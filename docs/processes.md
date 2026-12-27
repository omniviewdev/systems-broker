# Linux processes

`internal/platform/linuxprocess.New()` returns an `extension.Probe` backed by the local Linux `/proc` mount. The probe also implements `extension.ActionProbe`. Its descriptor ID is `processes`. `NewAt(root)` reads a filesystem fixture rooted at `root`, including `proc/` and `etc/machine-id`. Fixture probes never send signals, even when the supplied root is `/`. Non-Linux constructors return an explicit unsupported capability and unsupported operation errors; they do not inspect a different operating system through Linux-shaped data.

The collector returns fresh typed `Batch` and `Record` messages. Returned snapshots must not be mutated by callers. It retains only bounded CPU sample values, never previously returned protobuf messages. The collector enforces native PID selection before returning records. Runtime owns pagination, snapshot sharing, watch differences, and action authorization. An unfiltered collection is a bounded sequential scan, not a kernel-atomic process-table snapshot. No subprocess, shell output, user-name lookup, or environment file supplies telemetry.

## Native selection

A nonzero `Request.filter.pid` selects only that PID through a direct pinned-directory lookup, without enumerating unrelated processes. Global identity and visibility checks still apply, and the collector may inspect the selected process's parent to establish a verified parent reference. Returned record IDs remain complete lifetime IDs, not numeric PIDs. An absent filter or PID zero requests the bounded full scan.

A nonempty `Request.filter.cgroup_subtree` selects processes whose cgroup v2 group is that group or one below it, for example `lxc/201` or `qemu.slice/300.scope`. It names a directory relative to the cgroup2 root with the syntax of `filter.resource_groups` roots (`"."` is the root; no empty, `.` or `..` component; at most 1024 bytes) and matches whole path components: `lxc/201` selects `/lxc/201` and `/lxc/201/ns/user.slice`, never `/lxc/2010` or `/lxc.monitor/201`. Membership is the `0::` line of the process's own `cgroup` file, read between the two `stat` reads that verify the record's lifetime and before any other file of the process, so a reused PID is never selected for its predecessor's group. Cgroup v1 lines never match, and paths are as the broker's cgroup namespace shows them. Every selected record carries that file as `cgroup`, whether or not the field was requested, so a client can check the selection. A process whose `cgroup` file cannot be read is counted in the limitations and leaves enumeration incomplete; it is not treated as outside the subtree. The full scan still opens every PID directory, but reads only the `stat` and `cgroup` files of an unselected process. Combined with a PID selector, the PID must also be inside the subtree. `ConfirmAbsent` proves a live process absent when its verified lifetime is now outside the subtree. Only the Linux `processes` probe accepts the selector: the runtime rejects it on every other probe with `INVALID_ARGUMENT`, and the Darwin and Windows process probes return `UNSUPPORTED`.

A broker built before this selector ignores the unknown field and returns every process. Clients that may talk to such a broker check that every returned record's `cgroup` is inside the subtree and treat a record outside it as a broker without the selector, never as a member.

Port, protocol, address, state, and namespace filters are unsupported and return `INVALID_ARGUMENT`, including when combined with a PID selector. They are never ignored.

A verified selected process has complete enumeration even if optional fields or its parent reference are unavailable. A missing selected directory yields an empty result; failed identity reads, lifetime races, and uncertain native visibility remain partial rather than being treated as proof of absence.

## Identity and lifetime

Every process reference contains the trimmed machine ID, boot ID, PID namespace link, PID visible through this proc mount, and `/proc/PID/stat` field 22. Machine ID comes from `/etc/machine-id`, with `/var/lib/dbus/machine-id` used when the first file is absent, inaccessible, or empty. An invalid nonempty machine ID is not replaced silently. Boot ID comes from `/proc/sys/kernel/random/boot_id`. PID namespace is the exact `pid:[inode]` link from `/proc/PID/ns/pid`. A record ID has this form:

```
host_id/boot_id/pid_namespace/pid/start_token
```

Missing host, boot, or collector namespace identity fails the collection. A process whose namespace or start token cannot be established is omitted with a partial-visibility report. There is no generated substitute identity. The start token has the kernel's exported clock-tick granularity.

Each numeric process directory is opened as a rooted directory handle. All process files are read through that handle, so directory replacement cannot redirect subsequent reads to a reused PID. The collector rereads stat and namespace after enrichment and parent inspection. A changed lifetime, parent PID, or namespace discards that record and marks the batch partial.

`parent_pid` remains the observed numeric PPID. `parent` is present only after reading a pinned parent directory, checking its namespace and lifetime twice, and confirming that the parent did not start after the child. A namespace change between the parent's stat reads also invalidates the reference. The child's final lifetime and PPID must still match. An inaccessible, vanished, or reused parent does not produce an invented parent reference; the child remains visible with a partial-visibility report. PPID zero has no parent reference.

## Basic fields and units

Basic collection reads stat, status, and the PID namespace link. It always supplies a stable reference, numeric PPID, name, state, cumulative user/system CPU counters, RSS, virtual bytes, and thread count for every returned process. The stat parser finds the final closing parenthesis before parsing numeric fields; spaces, newlines, and parentheses inside `comm` do not shift field offsets.

The five basic metrics (`cpu_user_ns`, `cpu_system_ns`, `rss_bytes`, `virtual_bytes`, and `threads`) have independent protobuf presence. Absent means unavailable; present zero means a measured zero. Linux returns all five present after validating stat and converting its counters, including zero values. Missing, inaccessible, malformed, or overflowing mandatory stat counters still omit the record rather than publishing invented zeros. Each returned record owns its metric storage; later records and snapshots cannot overwrite it.

`user_id` and `group_id` are the real numeric credentials, the first entries in the `Uid` and `Gid` status lines. They are not effective credentials or resolved names. An empty ID means unavailable, never UID/GID zero. Missing or malformed credentials mark the batch partial.

CPU counters are cumulative nanoseconds. Conversion uses the native ELF `AT_CLKTCK` value for `USER_HZ`, not an assumed 100 and not kernel `CONFIG_HZ`. Fractional nanoseconds round down. Missing native clock frequency makes collection unsupported instead of returning incorrectly scaled counters. RSS multiplies stat's page count by the native page size. Virtual memory is already bytes. Overflow or malformed mandatory counters omit the affected record and report partial visibility.

`start_unix_nano` adds converted start ticks to `/proc/stat`'s `btime`. Its wall-clock accuracy is limited by the second-granularity boot timestamp. Zero means that the wall-clock start estimate was unavailable; the stable start token is still retained. Start timestamps do not participate in CPU rate calculations.

## Explicit enrichment

An empty `Request.fields` requests only the basic fields. Optional fields use their protobuf names:

| Requested field | Native source | Presence |
| --- | --- | --- |
| `executable` | `exe` link, without following its target | Optional string; deleted suffix is preserved |
| `arguments` | NUL-separated `cmdline` | Argument boundaries and empty arguments are preserved |
| `read_bytes`, `write_bytes` | Corresponding `io` counters | Independent optional cumulative byte counters |
| `cgroup` | Structured `cgroup` lines | All hierarchy lines, with the final newline removed |
| `cpu_cores` | Consecutive cumulative counter samples | Optional one-logical-CPU-normalized usage |

Basic protobuf field names are accepted but do not suppress required identity or cumulative counters. Unknown fields are rejected. Environment fields are rejected even when explicitly requested. The collector never opens `environ`. Arguments can themselves contain credentials; callers must explicitly opt in and apply their own access policy.

A requested enrichment failure leaves its value absent or empty and marks the batch partial. An empty command line is valid, for example for kernel threads. Repeated argument fields and the cgroup string lack independent protobuf presence bits; the request and batch limitations distinguish an empty result from an unavailable one. Oversized, unterminated, or malformed arguments are not returned as if complete.

## CPU delta semantics

Requesting `cpu_cores` enables a bounded per-probe sample map. Samples use Go monotonic timestamps captured after the final stat read. The value is `(delta user nanoseconds + delta system nanoseconds) / elapsed monotonic nanoseconds`. A value of `1.0` means one fully utilized logical CPU, or 100% on a one-core scale. Values can exceed one and are never divided by machine CPU count or clamped.

The first sample for a stable reference has no `cpu_cores` value. This expected baseline absence is described in limitations without marking an otherwise complete snapshot partial. Cumulative counters remain mandatory. Decreasing counters produce no rate and mark the batch partial. Reused PIDs receive a new baseline. Each lifetime keeps two samples: the latest, and the one before it, at least 250 ms older. A rate is measured against the newest kept sample that is 250 ms to 30 s older than the new one, so a collection just after another one measures against the earlier sample. A new sample closer than 250 ms to the latest is not kept, so a later collection still has a long enough interval; otherwise it becomes the latest and the latest the earlier one. A sample older than 30 s is never used. The sample map is keyed by lifetime, so collections do not take each other's baselines away. A complete unfiltered collection replaces the map, pruning exited or unavailable entries. A filtered or incomplete collection (PID, cgroup subtree, or an interrupted scan) updates only the lifetimes it read and keeps every other sample with its own time; a complete PID selection also drops that PID's ended lifetimes. Samples older than 30 s are dropped, and the map holds at most `maxProcesses` lifetimes, two samples each: one complete collection, and the lifetimes filtered collections selected since. Cancelled collections publish neither a batch nor a new sample map. CPU collections are serialized with cancellation-aware waiting; other probes do not share this gate.

## Bounds and visibility

One scan visits at most 65,536 numeric PIDs and 69,632 total directory entries, reading names in batches of 128. Native files are read with nonblocking opens, regular-file checks, cancellation checks, and individual byte limits. Stat is capped at 16 KiB; status and each optional file are capped at 64 KiB. Global proc stat and mount information are capped at 1 MiB. The total native-byte budget is 64 MiB per collection, including repeated lifetime checks. Arguments are additionally bounded to 4,096 per process and 65,536 across a collection. Limit exhaustion is reported as partial, never complete visibility.

The collector reports aggregated counts for permission failures, vanished files, malformed data, read failures, lifetime races, unavailable parents, and resource limits. It does not retain an unbounded diagnostic entry for every failed PID. Metadata identifies the collector PID namespace and procfs source. Every collection explicitly sets `enumeration_complete`. A full scan proves complete membership only after reaching the directory's end, verifying every encountered process lifetime and namespace, and confirming unrestricted proc mount visibility. Missing identities, interrupted enumeration, hidden processes, unknown mount visibility, and collection-wide limits leave membership incomplete. Field-only failures, including unavailable credentials, requested enrichment, wall-clock boot time, or parent references, still mark the batch partial but do not invalidate independently verified membership. Runtime may therefore remove exited processes when only field quality is partial; it must retain unseen rows when membership remains unknown. Processes hidden entirely by an undetectable namespace or credential restriction cannot be counted; a successful scan describes this proc mount and caller's view, not every process on the physical host.

When a partial scan omits prior rows, the optional Go-only `extension.MembershipProbe` contract lets runtime request targeted absence proofs without changing wire metadata. The Linux probe opens fresh bounded procfs roots for each proof pass; it keeps no previous-record cache and does not change CPU samples. A missing PID directory proves removal only when proc mount visibility is verified unrestricted. A pinned stat with the same PID and a different start token proves that the old lifetime ended without inventing a namespace. A matching start token, inaccessible identity, missing stat inside an existing directory, unknown mount visibility, or a reached proof limit leaves that candidate unproved and retained. A changed verified host/boot identity or exclusion by the PID selector proves that the old row left this query. Independent candidate uncertainty returns one bounded error alongside any proven removals; whole-pass identity failures and cancellation return an error and no proofs. This targeted pass has the same 65,536-candidate and 64 MiB native-read bounds as collection, with the existing per-file limits and collection context.

## Typed process actions

The action request must use `EXECUTE`, a complete `Action.process` reference, and a signal in 1 through 64. Signal 15 is terminate (`SIGTERM`), and signal 9 is force terminate (`SIGKILL`). Other accepted values send the corresponding typed signal; there is no arbitrary command or process-modification API. If `Request.id` is supplied, it must match the complete reference.

Server runtime denies actions by default. Calling the low-level `ActionProbe` directly does not replace the runtime policy boundary. Deployments must explicitly authorize the probe, operation, and target before allowing execution.

The native implementation calls `pidfd_open` first, then verifies host ID, boot ID, target namespace, PID, and start token against a pinned process directory before `pidfd_send_signal`. It also refuses proc mounts whose PID numbering differs from the caller's PID namespace. The pidfd remains open until the signal operation completes. A PID reused after opening cannot redirect the signal. Old kernels, denied pidfd calls, stale references, process exit, cancellation, and descriptor exhaustion return explicit protocol errors. There is no `kill(pid, signal)` or other PID-only fallback.

A successful response acknowledges that the kernel accepted the signal. It does not claim the process exited and does not synthesize an exit record. Actual exit appears through later inspection or runtime watch reconciliation. A pidfd cleanup failure returns an error even if the kernel already accepted the signal; the probe never retries the action.

## Validation

Portable parser tests cover unusual command names, malformed fields, unit conversion, status credentials, I/O, namespace links, and boot timestamps. A stat fuzz target checks parser safety and accepted-value round trips. Linux fixture tests cover explicit enrichment, immutable batches, missing files, permission errors independent of test UID, process exit, PID reuse, parent reuse, visibility restrictions, cancellation, byte bounds, and monotonic CPU deltas. Action tests cover all identity components, pidfd-first ordering, reuse during verification, default fixture denial, native error propagation, cancellation, and PID namespace mismatch. A Linux integration test sends `SIGTERM` only to its own child test process through a real pidfd and records missing prerequisites as skips.

`BenchmarkParseStat` measures parser allocations and throughput. `BenchmarkSequentialScan` measures sequential fixture scans with 16, 128, and 1,024 processes. These tests and benchmarks are supplied for integration verification; no runtime-support or performance claim follows from their presence alone.
