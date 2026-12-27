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
| host.drive-topology | Linux sysfs block topology, drive identity, enclosures and slots without device commands; with `--allow-enclosure-queries`, read-only SES pages 1, 2, 7 and 10 from enclosure processors | Opt-in (`--allow-drive-topology`) bounded unary snapshot |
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

## Drive topology probe

`host.drive-topology` is registered only with `--allow-drive-topology` (`bootstrap.Options.AllowDriveTopology`, `client.LocalOptions.AllowDriveTopology`); `--allow-device-details` does not imply it. Without the flag its capability reports `CAP_POLICY_DENIED` on Linux and `UNSUPPORTED_OS` elsewhere. It accepts only a bare unary `LIST`, never enters polling, replay or retention, and declares the operation capability `drive.topology`, and `enclosure.status` only with `--allow-enclosure-queries`. Use `client.DriveTopology` for typed access and `client.DriveSlotEvidence` for how strongly a slot names its drive (`enclosure`: SES page 10; `two-readers-agree`: kernel and HBA agree; `one-reader`: the HBA's number only; `brokerctl` prints it per slot), `observation.DriveTopologyCapabilities` and `observation.DriveTopologyOutcome` for capability evidence, and `brokerctl host drives --allow-drive-topology` for inspection. `client.DriveTopology` returns `INCOMPATIBLE_VERSION` for a snapshot that breaks the join rule: a drive named in two slots, a named drive without its record, or a named slot that has conflicts, is not `OCCUPIED`, or has join `UNSPECIFIED` or `KERNEL_LINK`. Record contents, identity keys and bounds are in [metrics](metrics.md#drive-topology).

### Passive by default

By default the probe sends no command to any device and reads no attribute whose read makes the kernel send one. It never opens a SCSI generic node. Enclosure processors report `ENCLOSURE_READ_NOT_GRANTED` and `enclosure.status` is denied by policy; slots come from kernel enclosure components and HBA bay numbers (see [metrics](metrics.md#passive-slots)). This is the default because NetApp IOM6 modules are reported to stall on `RECEIVE DIAGNOSTIC RESULTS` for pages 1, 2 and 10, after which the shelf resets and drops its disks, and because a processor that answers BUSY receives the same command again from the kernel mid-layer (reported at about 120 times a second on a test device) for up to 30 seconds.

The kernel enclosure component attributes `status`, `fault`, `active`, `locate` and `power_status` are never read: each read calls `ses_get_page2_descriptor`, which sends `RECEIVE DIAGNOSTIC RESULTS`. Whether an attribute is safe depends on the driver that serves it, not on its name. The virtio-blk disk attribute `serial` sends `VIRTIO_BLK_T_GET_ID` to the device and waits without a timeout, so a virtio disk's serial is taken from udev's database (`ID_SERIAL` in `/run/udev/data/b<major>:<minor>`, written when udev added the device) only when the same entry holds udev's `disk/by-id/virtio-<serial>` link, and is otherwise left absent. The mptsas `enclosure_identifier` requests a configuration page from the adapter and resets the adapter when that request times out, so it is not read on mptsas hosts (this includes VMware's emulated LSI Logic SAS adapter). Every other attribute the probe reads was checked, per serving driver, in the kernel source (6.8, 6.12 and later) and returns data the kernel already holds. A test records every opened path with inotify on SAS, SATA, NVMe, virtio, RAID and mptsas fixtures and fails for a forbidden attribute or for any attribute not reviewed for the driver that serves it.

| Attribute | Serving driver | What the read does |
| --- | --- | --- |
| `dev`, `size`, `removable`, `hidden`, `partition`, `start`, `queue/rotational`, `queue/logical_block_size`, `queue/physical_block_size` | block layer | returns the device number, cached capacity, disk flags, partition fields and queue limits |
| `dm/name`, `dm/uuid` | device-mapper | copies the mapped device's name and UUID |
| `vendor`, `model`, `rev`, `type`, `state`, `wwid`, `vpd_pg80` | SCSI mid-layer (any SCSI host: SAS, SATA through libata, USB, iSCSI, FC, RAID passthrough) | returns the INQUIRY strings and VPD pages cached at scan or rescan; `wwid` is derived from the cached page 0x83 |
| `proc_name` | SCSI host | returns the driver name |
| `raid_level`, `path_info` | hpsa, smartpqi | return values cached from the controller's last report |
| `sas_address` | SAS transport | returns the address from the cached port identify data |
| `enclosure_identifier`, `bay_identifier` | SAS transport, then mpt3sas/mpt2sas, mpi3mr, smartpqi | return cached device data |
| `bay_identifier` only | mptsas | returns cached device data; `enclosure_identifier` is not read (see above) |
| `serial`, `model`, `subsysnqn`; namespace `wwid` | NVMe core | return identify data cached at controller and namespace scan |
| `name`, `serial` | MMC core | return the card identification read at card detection |
| enclosure `id` | enclosure class, ses | returns the logical identifier from the page 1 copy the kernel took at registration |
| component `slot`, component `device` link | enclosure class | return the stored slot number and the linked device |
| `/run/udev/data/b<major>:<min>` | udev (a file, not sysfs) | udev's database of the device |

The virtio-blk `serial` attribute is never read. Files under `/proc` (mounts, disk statistics) and identity files under `/etc` are read as for the other probes; none sends a device command. Without the enclosure query grant the probe declares no `enclosure.status` operation, so `observation.DriveTopologyCapabilities` reports it as denied by policy before any collection.

### Enclosure queries (`--allow-enclosure-queries`)

`--allow-enclosure-queries` (`bootstrap.Options.AllowEnclosureQueries`, `client.LocalOptions.AllowEnclosureQueries`, `brokerctl --allow-enclosure-queries`) is a separate grant, off by default, and requires `--allow-drive-topology`. **Risk:** some enclosure modules are reported to stall on these commands and reset, dropping their disks; a busy processor receives repeated commands from the kernel for up to 30 seconds. Grant it only for enclosures known to tolerate SES queries. Processors identified as NetApp IOM3, IOM6 or IOM12 (SCSI vendor `NETAPP`, model containing `IOM`), the same modules sold as IBM N series shelves (vendor `IBM`, model starting with `EXN`, such as EXN3000 and EXN3500), and processors whose vendor or model cannot be read are refused even with the grant and report `ENCLOSURE_READ_REFUSED_KNOWN_RISK`.

With the grant, SES access is limited to `RECEIVE DIAGNOSTIC RESULTS` for pages 1, 2, 7 and 10 with an allocation length of 65532 bytes, sent through `SG_IO` on the read-only opened SCSI generic node of a type-13 enclosure processor; the node's device number must match sysfs before and after the open. No command is sent to disks, so a sleeping disk is not woken.

- Commands per processor: at most four per collection (one per page). The broker does not repeat a page. After a failed command it sends no further page to that processor in that collection, except that an ILLEGAL REQUEST answer to the optional page 7 is followed by page 10.
- Timeout: each command uses the kernel `ses` driver's own 30-second timeout. A shorter timeout would start SCSI error recovery (abort, then device, bus or host reset) on the HBA that also carries production disks. While the device answers BUSY, the kernel mid-layer requeues the same command until it completes or the timeout expires.
- Refusal after failure: after a command times out or fails in transport (the kernel or HBA aborted or reset it), this broker process never queries that processor again; it reports `ENCLOSURE_READ_DEFERRED`. The processor is recognised by the SAS address of its own end device, which survives an IOM reset or re-registration, and also by its SCSI generic device number and SCSI address. A CHECK CONDITION (for example UNIT ATTENTION after another host reset the device) is a device answer and is not refused. The refusal belongs to one broker process: a second session, a reconnect, or another host sharing the shelf keeps its own record and may query the processor again.
- No restart: `SG_IO` runs with every blockable signal blocked on its thread, so a signal cannot restart the call and send a second command.
- One outstanding request: a processor has at most one outstanding read per broker process. The collection stops waiting at its deadline; the command keeps its processor `BUSY` until the kernel returns. At most four processors are read concurrently.
- Process exit: the broker exits promptly while a command is pending, whether its client closes the session or is killed. Process exit ends the thread waiting in `SG_IO`; the kernel keeps the request as orphaned until the device answers or the 30-second timeout expires, and then frees it. The command is not sent again. A command that times out goes through normal SCSI error handling (abort, then device reset if the abort fails), as any timed-out command of the kernel `ses` driver does.
- Several broker processes (for example two sessions to one host, or a reconnect while an old broker is still exiting) do not share the per-processor gate or the refusal record; each can have one command outstanding at the same processor.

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
