# Native Darwin and Windows probes

`internal/platform/portable` exports only these constructors:

- `Processes() extension.Probe`: `processes`.
- `Network() []extension.Probe`: `network.interfaces`, `network.sockets`, `network.routes`, and `network.neighbors`.

All probes return immutable typed snapshots. The runtime supplies shared polling, snapshot differences, paging, and watch delivery. These collectors do not claim complete event capture. Connections and processes that exist only between samples can be missed. No collector exposes a mutation surface, collects environment variables into records, launches a command, or changes privilege state. Linux constructors report unsupported because Linux uses its dedicated native probes.

## Runtime verification status

Darwin and Windows have native implementations, not synthetic fallbacks. Native API availability and permissions are checked on the running host. Platform runtime support still requires conformance on that actual operating system and architecture. **Windows runtime remains unverified until an actual Windows host runs the conformance tests. Cross-compilation does not verify Windows runtime support.** Darwin conformance is also explicit and opt-in; the presence of implementation code is not a recorded test pass.

The native ABI layouts target Darwin and Windows amd64/arm64. No Endpoint Security entitlement, installed agent, ETW session, administrator elevation, or debug privilege is assumed.

## Processes

Process metadata separates field visibility from enumeration coverage. `enumeration_complete=true` proves a successful, bounded enumeration of addressable user processes, even when optional metrics, SIDs, paths, arguments, or process state remain unavailable. PID 0 is the native kernel/idle entry, not an addressable user-process lifetime. Omitted positive-PID records, including Darwin records lost during identity revalidation, prevent this claim. Empty user-process results also do not establish completeness. Failed or capped collections never return a successful completeness claim. This lets the runtime remove exited processes after complete enumeration without treating missing fields as missing resources.

### Darwin

Process discovery uses a bounded `sysctl(KERN_PROC_ALL)` snapshot. The process reference contains the native `gethostuuid` host UUID, `kern.bootsessionuuid`, namespace `host`, PID, and the complete native creation timestamp in microseconds. It never truncates creation identity to milliseconds. Parent references are attached only when an observed parent creation precedes the child.

`proc_pidinfo(PROC_PIDTASKINFO)` provides cumulative user/system CPU time, resident and virtual memory, and thread count. Native `hw.tbfrequency` converts hardware Mach ticks to nanoseconds, including under Rosetta where `mach_timebase_info` can describe a translated timebase instead. Every return size is checked; a denied or short native read leaves all five metric fields absent. A successful read preserves measured zeros. An invalid CPU conversion or negative thread count leaves only the affected field absent. The kernel process state and effective numeric user/group identities come from the native process record. Read/write byte counters remain absent because this snapshot does not expose them.

Short command names come from the kernel process record. When the command fills its native buffer, the collector can recover the executable basename with `proc_pidpath`. A bounded, target-local cache avoids repeating path reads for the same verified execution. If the image cannot be verified, keep the kernel name. A display name is not a process identifier.

The full executable path is returned only when `Request.fields` explicitly includes `executable` or `process.executable`. Reading a path locally to recover a basename or verify application artwork does not expose that path in the table. Arguments use `kern.procargs2` only for `arguments` or `process.arguments`. Darwin returns arguments and a trailing environment area in one native buffer. The collector decodes exactly the counted arguments, never decodes the environment area, and immediately clears the entire temporary buffer. Environment fields are policy-denied. Arguments themselves can contain sensitive data and therefore remain opt-in.

Creation identity is rechecked after metrics and lazy enrichment. Exited, inaccessible, or reused PIDs are omitted with explicit partial-visibility metadata. A denied metric read preserves the native process identity and marks the collection partial. Each optional metric field distinguishes an absent unknown value from a present measured zero, independently of batch-level visibility caveats.

### Windows

`NtQuerySystemInformation(SystemProcessInformation)` provides process discovery, parent PID, native 100-nanosecond creation lifetime token, cumulative CPU, working set, virtual memory, thread count, and I/O byte counters. Known metrics remain present even when zero; checked CPU conversions leave an invalid counter absent without discarding the other snapshot metrics. Native creation identity remains at full precision. The host identity is the 64-bit registry view's `MachineGuid`; boot identity is `SystemBootEnvironmentInformation.BootIdentifier`.

The process namespace is `windows:silo:<id>`. It comes from `NtQueryInformationProcess(ProcessMembershipInformation)` when supported. Older kernels use the current job's `JobObjectSiloBasicInformation`. `IsProcessInJob` may prove the root silo only when the process belongs to no job. An unresolved namespace remains unknown and partial; it is never falsely labeled as the host silo.

Read-only process handles are checked against the snapshot creation token before enrichment. User identity is the access token's user SID. Group identity is the token's primary-group SID. Numeric UID/GID fiction and account-name inference are not used. Every token and process handle closes within the current process iteration. Protected-process access failures preserve native snapshot metrics and mark SID or enrichment fields unavailable. No `SeDebugPrivilege` enablement is attempted.

`QueryFullProcessImageNameW` and `NtQueryInformationProcess(ProcessCommandLineInformation)` provide opt-in executable paths and arguments. `CommandLineToArgvW`, through the native Windows wrapper, applies Windows quoting semantics. No process environment memory is read. Windows does not expose one meaningful process state through this process snapshot; `state` remains unknown and the limitation is reported.

The implementation deliberately does not import gopsutil's process package on Windows: the inspected version enables debug privilege from package initialization. Darwin gopsutil process status and network methods were also rejected where they invoke commands or fail to validate native return sizes. The portable collectors instead call the native interfaces directly.

## Networking

### Interfaces

Go's `net` package supplies native interface identity, hardware address, MTU, flags, and addresses. Darwin counters use routing `sysctl(NET_RT_IFLIST2)` and 64-bit `if_data64` fields. Windows counters use IP Helper `GetIfEntry2`, including unicast and non-unicast packet counters. Inaccessible counters or addresses preserve the interface record and mark the collection partial.

Windows network namespace additionally includes `/compartment:<id>` from `GetCurrentThreadCompartmentId`. The native thread remains locked throughout network collection so the compartment and collected data refer to the same thread context. Socket owner process references retain the process silo namespace, not the network compartment namespace.

### Sockets and ownership

Darwin uses `PROC_PIDLISTFDS` and `PROC_PIDFDSOCKETINFO` to enumerate TCP/UDP sockets referenced by accessible process file descriptors. It groups duplicate references to the same native socket identity and preserves every known stable process owner. Socket identity combines the native socket object and its generation counter, without exposing the kernel pointer in record IDs. Processes are revalidated after their descriptor scans. Unreferenced kernel sockets, fileport-only references, inaccessible processes, and concurrent descriptor transfers can remain invisible.

Windows uses `GetExtendedTcpTable` and `GetExtendedUdpTable` for IPv4 and IPv6. Each accessible protocol/family table contributes independently; failed tables are reported, not silently discarded. Process snapshots bracket the tables. A reported owning PID becomes a process reference only if its native creation identity matches before and after collection.

Windows IP Helper reports one owning PID per row, not every holder of a duplicated or shared socket handle. It also exposes no socket lifetime cookie. Windows record IDs use endpoint, reported PID, and duplicate-row occurrence. Identical native rows remain separate records, but socket reuse between samples can be indistinguishable.

**Both native socket backends set `ownership_complete=false`.** Known owners are useful observations, not proof of complete ownership. PID and endpoint filters never invent an owner to satisfy a request. IPv6 scope identifiers are retained for scoped addresses.

### Routes and neighbors

Darwin reads the native routing table using bounded routing `sysctl` messages. Routes retain destination prefix, gateway, interface, and address family. The exposed routing snapshot does not provide policy-table or route-priority fields; those fields are unknown, not inferred. Link-layer neighbor records report native presence, incomplete, failed, or permanent information. They do not claim a complete neighbor reachability-state machine.

Windows uses `GetIpForwardTable2` and `GetIpNetTable2`. Native tables are released with `FreeMibTable` on all successful allocations, including cancellation and mapping failures. Route priority is the native route metric; it does not include the separate interface metric. Neighbor states come from the native reachability enumeration. Missing native APIs produce unsupported capability/status, not an empty synthetic table.

## Bounds and cancellation

Collections have a maximum ten-second context budget, shortened by the caller's deadline or `timeout_ms`. Cancellation is checked before and between native calls and inside mapping loops. The collectors create no background goroutines. Synchronous native calls cannot be interrupted mid-call by a Go context; the API selection avoids remote lookups and blocking command execution. Darwin `gethostuuid` receives a native timeout of at most one second, shortened by the remaining deadline.

Native variable-size buffers are capped at 32 MiB. Size-race retries are finite: three Darwin sysctl reads, four Windows system/IP table reads, and three Windows command-line reads. Limits cover 65,536 processes, 262,144 sockets/descriptors or route/neighbor records, 4,096 interfaces, 65,536 interface addresses, 32,768 arguments, one MiB per native argument buffer, and 32 MiB aggregate process enrichment. Windows route/neighbor APIs allocate their own native result; the collector checks record bounds before traversal and promptly frees that native allocation. Native OS allocation itself is controlled by the API, not a caller-specified buffer.

Native ABI offsets and read-attempt limits are named constants. Native buffer lengths and narrowing conversions are checked before traversal or calls. Windows IP Helper calls retain Go buffers and size pointers through the native return; native route and neighbor rows are traversed by reference rather than copied. Process-lifetime library/function caches contain only fixed native symbols, never telemetry. Keeping those handles cached avoids repeated allocation, leaked loader references, and invalidated function pointers.

A hard bound failure returns `RESOURCE_EXHAUSTED` rather than silently truncating a snapshot. Permission restrictions, missing fields, disappeared resources, descriptor growth, and table coverage gaps are reported through bounded partial-visibility metadata. If limitation metadata reaches its bound, the last entry explicitly reports omitted limitation details.

## Tests

Deterministic tests cover lifetime dimensions, PID reuse, parent references, lazy field policy, cancellation, environment policy, ABI sizes, time conversion, counted argument parsing, sockaddr bounds, native process mapping, absent versus measured-zero process metrics in JSON, independent record ownership, TCP/UDP endpoint mapping, and incomplete ownership.

Completeness regressions also distinguish field-only caveats from missing process identities and preserve the optional metadata field's unknown, false, and true states.

Run real conformance on each actual target host, from the module root:

```sh
GOWORK=off BROKER_NATIVE_CONFORMANCE=1 go test ./internal/platform/portable -run Native -count=1
```

On Windows PowerShell, set `$env:GOWORK='off'` and `$env:BROKER_NATIVE_CONFORMANCE='1'`, then run the same `go test` command. These are development test commands, never telemetry commands.

Native conformance observes the test process, validates creation identity and metrics against native self state, checks opt-in executable/arguments and SID semantics, confirms environment exclusion and immutable snapshots, creates real TCP/UDP listeners, validates their stable process associations, compares interfaces with Go's native network view, and validates native route/neighbor records. An empty neighbor table is valid. Skipped native tests do not establish platform support.

## Native reference material

- [Microsoft: querying the current job](https://learn.microsoft.com/en-us/windows/win32/api/jobapi2/nf-jobapi2-queryinformationjobobject).
- [Microsoft hcsshim: native silo information layout](https://github.com/microsoft/hcsshim/blob/main/internal/winapi/jobobject.go).
- [Native process information classes and membership structure](https://github.com/winsiderss/systeminformer/blob/master/phnt/include/ntpsapi.h).
- [psutil's native Darwin process code and hardware tick-frequency rationale](https://github.com/giampaolo/psutil/blob/master/psutil/arch/osx/proc.c).
