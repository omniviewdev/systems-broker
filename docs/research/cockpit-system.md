# Cockpit system administration feature catalogue

Research date: **2026-11-14**. Scope: information, observation, typed configuration and actions for Broker/SDK consumers. This is not a Cockpit frontend port or an implementation report.

**Result:** 178 source-backed capability records. Priorities: 49 P0, 102 P1, 27 P2. The matching JSONL contains one record per feature, with separate view/observe/configure/mutate operations, provenance, privilege, native alternatives, current gaps and safety/performance notes.

## Revision, license and evidence contract

| Project | Released reference checked | Source actually inspected | License and scope |
|---|---|---|---|
| Cockpit | [372](https://github.com/cockpit-project/cockpit/releases/tag/372), published 2026-11-10; [release API](https://api.github.com/repos/cockpit-project/cockpit/releases/latest) | main **81517745c50d4be3e30403c9bcc2f6ce9d226b14**, commit 2026-11-13T09:44:41+01:00 | Mixed repository: LGPL-2.1-or-later, GPL-3.0-or-later, MIT, BSD-3-Clause and CC-BY-SA-3.0. Inspected package sources generally carry LGPL-2.1-or-later; Python bridge/metrics code carries GPL-3.0-or-later. [License list][src-license], [bridge header][src-bridgegpl]. |
| cockpit-ostree | [227](https://github.com/cockpit-project/cockpit-ostree/releases/tag/227), published 2026-11-04; [release API](https://api.github.com/repos/cockpit-project/cockpit-ostree/releases/latest) | main **dcd337b3804883614b4538c5c2bf6477c7e66646**, commit 2026-11-12T10:19:08+01:00 | Source header and RPM spec: LGPL-2.1-or-later; package.json uses LGPL-2.1 label. [Pinned spec][src-oslicense]. |

Current-main findings are **not automatically release-372/227 guarantees**. In particular, DNF5 backend selection changed after the latest Cockpit release. Rolling official documentation was read on the research date. Every source reference below pins the inspected commit; version-sensitive support still requires runtime capability discovery on each target.

Public clones reside under systems-broker/.research/CockpitSystemResearch/. No public project application, installer, package manager, report, scan, service action or diagnostic probe was run. No user inventory, credentials or report payload was collected or uploaded. No GPL/LGPL/AGPL code or assets are copied into MIT Broker/Console; only behavior and native-interface ideas are extracted. Any future native library linkage requires independent dependency/license review.

Primary documentation: [Cockpit feature internals](https://docs.cockpit-project.org/cockpit-guide/latest/guide/features.html), [privileges](https://docs.cockpit-project.org/cockpit-guide/latest/guide/privileges.html), [authentication](https://docs.cockpit-project.org/cockpit-guide/latest/guide/authentication.html), [official applications index](https://cockpit-project.org/applications), [PCP documentation](https://pcp.readthedocs.io/en/latest/). Source takes precedence when rolling prose is demonstrably older.

## Packaging and ownership: do not turn every application into core

| Component | Ownership/classification | Inspected backend and availability |
|---|---|---|
| Overview, hardware, services, timers, logs, terminal, accounts, metrics | Core cockpit-system | Systemd/public Linux data plus native bridge. users and metrics enter system.list. [Package placement][src-pkplacement], [manifest][src-manifest]. |
| Network and firewall | Optional Cockpit-team component, same repository: cockpit-networkmanager | NetworkManager D-Bus; firewalld D-Bus if installed; systemd service state. Module manifest gates NetworkManager presence. |
| Updates **and Applications** | Optional Cockpit-team component, same repository: cockpit-packagekit | Applications is placed in packagekit.list, not an unconditional core package. PackageKit or selected DNF5; AppStream local metadata. [Placement][src-pkplacement], [backend selection][src-pkmanager]. |
| Historical metrics | Core metrics view with optional PCP libraries/services | Native internal live metrics work without historical PCP archives. History requires bindings and recorded PCP data. Current source has Python PCP bridge, not a separately spawned legacy cockpit-pcp process. [Bridge][src-pcp], [current channels][src-metriclive]. |
| SELinux | Optional Cockpit-team component: cockpit-selinux | SELinuxfs condition; lib-policy tooling and setroubleshoot services must exist. |
| Diagnostic reports | Optional Cockpit-team component: cockpit-sosreport | Manifest requires sos. Upstream RPM template explicitly omits this package on SUSE; this does not prove all downstream builds lack it. [Packaging conditions][src-sospackaging]. |
| Kernel dumps | Optional Cockpit-team component: cockpit-kdump | Manifest requires kexec and excludes Arch; kdump service/configuration and boot memory reservation are independent prerequisites. [Manifest][src-kdumpmanifest]. |
| OSTree updates | Separate **official Cockpit-team** repository: cockpit-ostree | rpm-ostree plus /sysroot/ostree; not PackageKit transactional updates. [Manifest][src-osmanifest]. |
| Session Recording, Subscription Manager, Insights integration | Vendor-developed optional applications/integration, not generic core recording | Official index places Session Recording and Subscription Manager under Red Hat-developed applications. Core Insights indicator only inspects timer and subscription capability. No session-recording implementation was inspected here. [Index](https://cockpit-project.org/applications), [indicator][src-insights]. |
| SUSE packages/repos/tukit/subscriptions/bootloader | Vendor-maintained applications, **not Cockpit-team core** | Official index labels SUSE separately; bootloader is listed pre-release. Capabilities are index-listed only in this slice, not source-verified. Their native package details belong to package research. |
| Cockpit Top, Sensors, Package Manager, Port Forward Manager, Sudo Manager, Cron Jobs, Update Gaps | **Third-party** applications | Official index places these under Third party. Descriptions are not core capability evidence. Sources/licenses were not audited here and no reuse permission is implied. [Index](https://cockpit-project.org/applications). |

Storage, file browsing/editing, Podman/container administration and virtual-machine administration are deliberately excluded. Core metrics can show disk throughput or links to a workload; this does not expand this slice into workload control.

### Source corrections and high-consequence boundaries

1. **Firewall is no longer limited to predefined services in the default zone.** Rolling Feature Internals says that, but current source handles active zones, interface/source assignment, custom services and ports. It still is not evidence of a general rich-rule/NAT/masquerading editor. Port Forward Manager is separately listed third-party. [Source][src-fwops].
2. **Custom NTP configuration includes chrony.** Rolling prose emphasizes timesyncd; current source handles chrony source fragments and parent sourcedir configuration too. [Source][src-time].
3. **Current live metrics explicitly use internal native Linux sampling.** PCP history and optional PCP channel contexts are distinct. CPU/memory attribution is cgroup-based. Do not infer a core process kill/renice interface from top-service tables. The index lists Cockpit Top separately as third-party. [Source][src-metrics], [channels][src-metriclive].
4. **DNF5 is capability- and OS-dependent.** Updates page calls the selector with a forced-PackageKit option unless current OS is ELN or RHEL >=11. Generic Applications/dependency helpers can choose a discovered DNF5 daemon without that gate. v0 daemon integration must not be described as universal replacement. [Selector][src-pkmanager], [updates initialization][src-updates].
5. **Automatic-update configuration is DNF4/DNF5, not APT parity.** The inspected automation backend returns null for non-DNF cases. Enabling automatic updates can configure reboot-when-needed; the UI warns that host will reboot. [DNF4][src-autodnf4], [DNF5][src-autodnf5], [dialog][src-autoschedule].
6. **A PackageKit security label is not a vulnerability scan.** Cockpit maps security update classification into an enum named CRITICAL; this is not CVSS or proof of exploitability. [Mapping][src-pkupdates].
7. **A request's superuser=try is not guaranteed elevation.** Routing uses an existing privileged peer if available, otherwise current user. require fails when no privileged peer is active. [Routing][src-super].
8. **User-systemd viewing is not proof of user-scope timer creation.** Source has system/session buses, but inspected paired timer writer uses /etc/systemd/system. Do not inherit that mismatch. [Scopes][src-scope], [writer][src-timerwrite].
9. **Network rollback is conditional.** Source uses a seven-second checkpoint and one-second settle, bypasses add/remove cases and proceeds if unsupported checkpoint creation yields none. These are reference behavior, not safety guarantees to copy. [Source][src-nmrollback].
10. **Restart-last comment does not create ordering.** Post-update dialog sorts Cockpit-related service names last, then starts restarts through map and Promise.all. Future native plan needs actual ordering and per-service outcomes. [Source][src-restarts].
11. **Diagnostic and remediation commands are not native APIs.** sos scrapes PTY output; SELinux suggested fixes can execute root shell commands; account creation is a shadow-utils command chain. Native Broker must not add generic command fallback to claim parity. [SOS][src-sos], [fix][src-fix], [accounts][src-usercreate].
12. **Some validation is mutation.** Kdump local-path validation creates and removes a temporary file. Its crash test syncs disks then triggers kernel SysRq crash. Neither belongs in passive discovery. [Write probe][src-kdumpwrite], [crash][src-kdumptest].
13. **Multi-host browser administration is deprecated and has a trust warning.** Official docs mark multi-host deprecated since 322 and warn that remote administration JavaScript can affect other connected hosts. Keep fleet orchestration separate and consume typed SDK data instead. [Authentication](https://docs.cockpit-project.org/cockpit-guide/latest/guide/authentication.html), [features](https://docs.cockpit-project.org/cockpit-guide/latest/guide/features.html).

## Exhaustive scope coverage checklist

| Covered domain | Records | Covered information and actions |
|---|---:|---|
| Host overview, identity, time and power | 21 | HOST capability table and native plan below |
| Performance and PCP history | 14 | MET capability table and native plan below |
| Services, sockets, paths, targets and timers | 20 | UNIT capability table and native plan below |
| Journal and log investigation | 9 | LOG capability table and native plan below |
| NetworkManager connections and interfaces | 24 | NET capability table and native plan below |
| firewalld firewall administration | 7 | FW capability table and native plan below |
| Local accounts, groups, sessions and SSH authorization | 21 | ACC capability table and native plan below |
| Authentication, privileges and native bridge semantics | 13 | AUTH capability table and native plan below |
| Software updates, automatic updates and applications | 21 | UPD capability table and native plan below |
| Optional official OSTree operating-system updates | 11 | OS capability table and native plan below |
| Diagnostics, SELinux and kernel dumps | 17 | DIAG capability table and native plan below |
| Total | 178 | All assigned system domains; explicit optional/third-party boundaries |

- [x] Host overview, hardware, identity, hostname, MOTD, clock, time zone, chrony/timesyncd, power, SSH fingerprints, tuning, crypto and SMT controls.
- [x] Current and historical metrics, PCP native bridge and version compatibility, cgroup/process attribution, sensor support, spike/log and boot correlation.
- [x] Services, sockets, targets, paths, timers, system/current-user scopes, runtime/file state, dependencies and asynchronous operations.
- [x] Journal detail/query/paging/follow/pause/search, cursor/permission/cancellation and core-dump context.
- [x] NetworkManager IPv4/IPv6, DNS/routes, MAC/MTU, bonds/teams/bridges/VLAN/WireGuard/Wi-Fi, secrets and conditional rollback.
- [x] firewalld service lifecycle, zones/assignments, predefined/custom services/ports and runtime/permanent state.
- [x] Local accounts/groups, password/lock/expiry/shell/membership, sessions/login history, SSH authorization keys and deletion consequences.
- [x] PAM/GSSAPI/certificate/SSH authentication, polkit/root bridge, privilege downgrade, domain membership and terminal/fleet trust boundaries.
- [x] PackageKit transactions, update details/history, dependency simulation, AppStream applications, DNF4/5 automation, restart/kpatch, immutable-system and backend limits.
- [x] Official OSTree deployments/diffs/trust/remotes/upgrade/rollback/rebase/pin/cleanup/reset and transaction events.
- [x] sos artifacts/collection/encryption/obfuscation/cancel, SELinux state/AVC/fixes/export, kdump readiness/config/export/probe/crash.
- [x] Native options, entities/relationships, event continuity, cancel/error/auth/idempotency/rollback and prioritized improvements.

## Detailed feature inventory

Each ID has a matching JSONL record. “View/observe” describes reference data and event access. “Configure/action” separates configuration from immediate mutations. Empty cells mean no operation evidenced for that feature, not unsupported on every possible addon. Priorities apply to future native capability work, not current implementation status. Query selections do not grant host mutation authority. All proposed Broker/SDK APIs remain proposals.

### HOST: Host overview, identity, time and power

**Platform/privilege:** Linux; systemd for hostnamed/timedated/logind; hardware-dependent fields. Most summary reads use session-user rights. Configuration requires OS authorization; hardware serials can require elevation.

**Current Broker gap:** Broker has host/identity collectors. Host configuration, power, tuning and richer hardware field parity are not established by supplied baseline.

**Native direction:** Typed Go providers using public hostname1/timedate1/login1 D-Bus; bounded direct procfs/sysfs/os-release reads.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.HOST.001 | OS, kernel, architecture and release identity | View: Distribution release fields; kernel and architecture context | — | Bridge /etc/os-release then /usr/lib/os-release; hostnamed and procfs helpers. [bridge][src-bridge], [manifest][src-manifest] | P0 |
| CP.SYS.HOST.002 | Machine identity and boot-relative uptime | View: Machine ID; uptime and inferred boot time<br>Observe: Uptime refresh | — | /etc/machine-id; /proc/uptime; bridge identity. [identity][src-identity], [bridge][src-bridge] | P0 |
| CP.SYS.HOST.003 | System model, asset serial and firmware inventory | View: Manufacturer/model; serial/asset label; chassis; BIOS vendor/version/date | — | DMI sysfs; Device Tree fallback; BIOS field mappings. [identity][src-identity], [hw][src-hw] | P1 |
| CP.SYS.HOST.004 | CPU model and topology summary | View: CPU model/count; threads-per-core context | — | /proc/cpuinfo; CPU count; lscpu for SMT dialog. [hw][src-hw], [machine][src-machine], [smt][src-smt] | P1 |
| CP.SYS.HOST.005 | Memory DIMM inventory | View: Available slot/capacity/type/module details | — | udev MEMORY_ARRAY_* properties with systemd 248+; dmidecode fallback. [hw][src-hw] | P2 |
| CP.SYS.HOST.006 | PCI hardware inventory | View: PCI hardware identifiers and labels | — | udev database PCI slot/class/vendor/model records. [hw][src-hw] | P2 |
| CP.SYS.HOST.007 | Static and pretty hostname editing | View: Static and pretty hostname<br>Observe: Property changes | Configure: Set static hostname; set pretty hostname | hostname1 SetStaticHostname and SetPrettyHostname. [hostname][src-hostname] | P1 |
| CP.SYS.HOST.008 | Message-of-the-day read, dismiss and edit | View: Current MOTD<br>Observe: MOTD changes | Configure: Edit with expected revision; dismiss locally | /etc/motd watch; replace with expected tag; browser-local dismissal. [motd][src-motd] | P1 |
| CP.SYS.HOST.009 | SSH host public-key fingerprints | View: Presented SSH key algorithm and MD5/SHA256 fingerprint<br>Observe: Refresh while dialog is open | — | sshd -T; systemd socket lookup; localhost ssh-keyscan; ssh-keygen fingerprints. [hostkeys][src-hostkeys], [hostname][src-hostname] | P1 |
| CP.SYS.HOST.010 | System date, time and timezone editing | View: Server time and zone<br>Observe: Time/zone changes | Configure: Set wall-clock time; set timezone | timedate1 SetTime/SetTimezone; date parses local input; timedatectl lists zones. [time][src-time] | P1 |
| CP.SYS.HOST.011 | NTP enablement and synchronization | View: NTP enabled and synchronized<br>Observe: NTP signals; synchronization polling | Configure: Enable NTP; disable NTP | timedate1 NTP/NTPSynchronized/SetNTP. [time][src-time] | P1 |
| CP.SYS.HOST.012 | systemd-timesyncd custom servers | View: Managed override servers and state | Configure: Replace managed server list; disable override while retaining list | /etc/systemd/timesyncd.conf.d/50-cockpit.conf. [time][src-time] | P1 |
| CP.SYS.HOST.013 | Chrony custom servers | View: Managed chrony source list | Configure: Enable/disable override; replace servers | cockpit.sources/cockpit.disabled; sourcedir reconciliation in /etc/chrony.conf. [time][src-time] | P1 |
| CP.SYS.HOST.014 | Immediate or scheduled reboot and poweroff | View: Schedule/message | Act: Reboot now/later; power off now/later; notify logged-in users | shutdown --reboot/--poweroff with delay/time and wall message. [shutdown][src-shutdown] | P1 |
| CP.SYS.HOST.015 | Scheduled shutdown inspection and cancellation | View: Pending shutdown kind/deadline<br>Observe: Schedule changes | Act: Cancel scheduled shutdown | login1 ScheduledShutdown; CancelScheduledShutdown. [shutdownstate][src-shutdownstate] | P1 |
| CP.SYS.HOST.016 | Previous unclean shutdown hint | View: Heuristic previous shutdown warning | — | last --system --limit=2 --time-format=iso shutdown reboot. [unclean][src-unclean] | P2 |
| CP.SYS.HOST.017 | Tuned performance profiles | View: Active/recommended/available profiles<br>Observe: Tuned/service state | Configure: Switch profile; disable tuning; start/stop tuned | Tuned D-Bus is_running/active_profile/recommend_profile/profiles2 or profiles/switch_profile/start/stop/disable. [tuned][src-tuned] | P2 |
| CP.SYS.HOST.018 | Cryptographic policy and FIPS state | View: Configured/effective policy; kernel FIPS/inconsistency | Configure: Choose policy; enable/disable FIPS when supported<br>Act: Reboot after change | Kernel fips_enabled; crypto-policies config; update-crypto-policies; fips-mode-setup; reboot. [crypto][src-crypto] | P2 |
| CP.SYS.HOST.019 | CPU SMT security mitigation control | View: SMT control availability and setting | Configure: Set/remove nosmt boot argument<br>Act: Save boot argument and reboot | lscpu; /proc/cmdline; kernelopt helper changes nosmt/mitigations then reboots. [smt][src-smt] | P2 |
| CP.SYS.HOST.020 | Optional Insights registration indicator | View: Timer-derived registration hint; subscription link | — | insights-client.timer and subscription manifest. [insights][src-insights] | P2 |
| CP.SYS.HOST.021 | Current-session login security summary | View: Last successful login time/host/terminal; failed-login count when available | — | Internal cockpit.LoginMessages.Get version-1 response; lastlog2 fallback. [loginsummary][src-loginsummary] | P1 |

### MET: Performance and PCP history

**Platform/privilege:** Linux procfs/sysfs/cgroups; PCP archives require installed PCP bindings and collected history. Aggregate metrics are usually unprivileged. Per-process I/O and archive/service operations can need extra rights.

**Current Broker gap:** Broker has live host/process/network collectors. PCP archive series and cgroup attribution are not established by supplied baseline.

**Native direction:** Reuse native Broker samplers; optional libpcp PMAPI provider for existing local contexts and archives.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.MET.001 | Aggregate and per-core CPU rates | View: CPU utilization<br>Observe: Periodic CPU series | — | /proc/stat aggregate/per-core user/system/nice counters. [metrics][src-metrics], [samples][src-samples] | P0 |
| CP.SYS.MET.002 | Memory, cache and swap usage | View: Used/free/cached memory; swap used<br>Observe: Memory/swap series | — | /proc/meminfo; used=total-available; cached=buffers+cached. [metrics][src-metrics], [samples][src-samples] | P0 |
| CP.SYS.MET.003 | Aggregate and per-device disk throughput | View: Read/write throughput<br>Observe: Host/device series and instances | — | Internal disk byte counters and rate derivation. [metrics][src-metrics] | P0 |
| CP.SYS.MET.004 | Per-interface network throughput | View: RX/TX rates<br>Observe: Interface series | — | /proc/net/dev receive/transmit counters. [metrics][src-metrics], [networkmetrics][src-networkmetrics] | P0 |
| CP.SYS.MET.005 | CPU hardware temperature | View: Supported CPU sensor readings<br>Observe: Celsius series | — | hwmon atk0110/cpu_thermal/coretemp/k8temp/k10temp sensors. [sensors][src-sensors], [metriclive][src-metriclive] | P2 |
| CP.SYS.MET.006 | Service, user and container CPU/memory attribution | View: Top service/user-slice/container groups<br>Observe: Group usage/instance changes | — | cgroup v1/v2 files; top five CPU/memory groups. [metrics][src-metrics], [cgroup][src-cgroup] | P0 |
| CP.SYS.MET.007 | Privileged cgroup disk I/O attribution | View: Top group read/write activity<br>Observe: Cgroup I/O rates | — | Walk /proc PIDs; read io/cgroup and sum by group. [metrics][src-metrics], [cgroup][src-cgroup] | P1 |
| CP.SYS.MET.008 | PCP context and metric-schema discovery | View: Bindings/context availability; units/types/instance domains<br>Observe: Requested local PCP live context | — | python3-pcp ctypes wrapper; PMAPI local/pmcd/archive contexts and metric descriptors. [pcp][src-pcp], [pcpcompat][src-pcpcompat] | P1 |
| CP.SYS.MET.009 | Historical PCP archive range browsing | View: Date/range CPU/load/memory/swap/disk/network history<br>Observe: Current archive refresh | — | PCP_LOG_DIR/pmlogger/hostname; interpolation; timestamp/sample limits; PCP <7 and >=7 mode APIs. [pcp][src-pcp], [pcpcompat][src-pcpcompat], [history][src-history] | P1 |
| CP.SYS.MET.010 | Metric spikes correlated with journal intervals | View: Minute spike counts; related logs | — | Normalized slope/80-percent display heuristic; journal time links. [spikes][src-spikes], [history][src-history] | P1 |
| CP.SYS.MET.011 | Boot and collection-gap markers | View: Boot boundaries; missing sample intervals | — | journalctl --list-boots JSON; PCP timestamps. [history][src-history] | P0 |
| CP.SYS.MET.012 | Historical collector enablement | View: Installed/running/enabled state | Configure: Enable history collection; disable history collection | PCP dependency install; pmlogger enable/start or stop/disable. [pcpconfig][src-pcpconfig], [split][src-split] | P1 |
| CP.SYS.MET.013 | Optional network metrics sharing | View: Sharing topology/state | Configure: Enable/disable sharing/dependencies | pmproxy; Redis/redis-server/Valkey dependency; firewall pmproxy opening. [pcpconfig][src-pcpconfig] | P2 |
| CP.SYS.MET.014 | Metric cadence, schema and rate continuity | View: Schema/cadence/validity<br>Observe: Ordered metadata/sample batches; close reasons | — | metrics1 metadata timestamps/interval/units/semantics/instances; instance changes resend metadata; initial rate false. [internalmetrics][src-internalmetrics], [protocol][src-protocol], [dbus][src-dbus] | P0 |

### UNIT: Services, sockets, paths, targets and timers

**Platform/privilege:** Linux systemd system manager; current-user session manager when available. System actions follow systemd/polkit. User actions use authenticated user bus, not arbitrary other-user buses.

**Current Broker gap:** Broker already has service inventory and Linux systemd typed actions. Rich relationships, timers, user scope and job continuity need explicit capability comparison.

**Native direction:** Public org.freedesktop.systemd1 manager/unit/type D-Bus APIs; typed owned timer-file transactions.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.UNIT.001 | Inventory for services, targets, sockets, timers and paths | View: Name/description; load/active/file state; inert unit files<br>Observe: Unit deltas | — | ListUnits/ListUnitFiles merge; aliases/templates handled. [types][src-types], [unitlist][src-unitlist] | P0 |
| CP.SYS.UNIT.002 | System and current-user manager scope | View: System units; user units | Act: Supported verb in chosen scope | System D-Bus plus current-user session bus. [scope][src-scope] | P0 |
| CP.SYS.UNIT.003 | Failed-unit filters and health summaries | View: Failures and state filters<br>Observe: Failed-unit changes | — | ListUnitsFiltered([failed]); PropertiesChanged health updates. [unitlist][src-unitlist], [unitwatch][src-unitwatch] | P0 |
| CP.SYS.UNIT.004 | Start inactive unit | — | Act: Start exact unit | StartUnit(unit, fail). [unitactions][src-unitactions], [unitmethods][src-unitmethods] | P0 |
| CP.SYS.UNIT.005 | Stop active unit | — | Act: Stop exact unit | StopUnit(unit, fail). [unitactions][src-unitactions], [unitmethods][src-unitmethods] | P0 |
| CP.SYS.UNIT.006 | Restart active unit | — | Act: Restart exact unit | RestartUnit(unit, fail). [unitactions][src-unitactions], [unitmethods][src-unitmethods] | P0 |
| CP.SYS.UNIT.007 | Reload service configuration | View: Reload availability | Act: Reload exact unit | ReloadUnit only if CanReload. [unitactions][src-unitactions], [unitmethods][src-unitmethods] | P0 |
| CP.SYS.UNIT.008 | Enable or disable unit-file activation | View: Unit-file activation state | Configure: Enable persistent unit; disable persistent unit | EnableUnitFiles/DisableUnitFiles then Manager.Reload. [unitmethods][src-unitmethods] | P0 |
| CP.SYS.UNIT.009 | Mask or unmask unit | — | Configure: Mask; unmask | MaskUnitFiles/UnmaskUnitFiles then Reload. [unitactions][src-unitactions], [unitmethods][src-unitmethods] | P1 |
| CP.SYS.UNIT.010 | Reset failed status | — | Act: Clear failure without starting | ResetFailedUnit. [unitactions][src-unitactions], [unitmethods][src-unitmethods] | P0 |
| CP.SYS.UNIT.011 | Runtime details, listeners and memory | View: Active-since; load errors/conditions; fragment path; listeners; memory<br>Observe: Selected unit detail changes | — | Type GetAll; Socket.Listen; MemoryCurrent polling. [unitrelations][src-unitrelations], [unitmethods][src-unitmethods] | P0 |
| CP.SYS.UNIT.012 | Dependency, ordering and activation graph | View: Typed relationship edges<br>Observe: Selected-unit graph | — | Requires/Requisite/Wants/BindsTo/PartOf/inverses; Conflicts/Before/After/OnFailure/reload/namespace; Triggers/TriggeredBy. [unitrelations][src-unitrelations] | P0 |
| CP.SYS.UNIT.013 | Timer last trigger and next run | View: Last trigger; next run; triggered service<br>Observe: Timer/clock changes | — | Timer GetAll; monotonic/calendar properties; realtime/monotonic mapping. [unitlist][src-unitlist], [units][src-units] | P0 |
| CP.SYS.UNIT.014 | Boot-delay and one-shot timer creation | — | Configure: Create boot-delay timer; create one-shot timer | Managed .service /bin/sh -c; .timer OnBootSec or dated OnCalendar; /etc/systemd/system. [timerwrite][src-timerwrite] | P1 |
| CP.SYS.UNIT.015 | Recurring calendar timer creation | — | Configure: Create recurring timer; multiple schedule times | Minutely/hourly/daily/weekly/monthly/yearly OnCalendar; enable/reload/start. [timerwrite][src-timerwrite] | P1 |
| CP.SYS.UNIT.016 | Edit supported managed timers | View: Supported timer definition | Configure: Edit recognized schedule/command | Marker-restricted edit; known calendar forms; one /bin/sh -c ExecStart. [timeredit][src-timeredit], [timerwrite][src-timerwrite] | P1 |
| CP.SYS.UNIT.017 | Delete custom timer and triggered files | View: Exact deletion paths | Act: Delete timer and associated custom files | Stop/reset/disable; resolve trigger fragments; delete /etc/systemd/system paths; Reload. [timeredit][src-timeredit] | P1 |
| CP.SYS.UNIT.018 | Locally pinned important units | View: Pinned unit list | Configure: Pin; unpin | Browser localStorage systemd:pinnedUnits. [unitmethods][src-unitmethods] | P2 |
| CP.SYS.UNIT.019 | Asynchronous job and final-state observation | View: Pending action and final state<br>Observe: State transitions; errors | — | Action D-Bus reply; runtime property/reload signals drive state; Detail view refreshes properties on JobRemoved result=done. [units][src-units], [unitmethods][src-unitmethods], [unitwatch][src-unitwatch], [servicedetail][src-servicedetail] | P0 |
| CP.SYS.UNIT.020 | Composite start-enable or stop-disable | — | Act: Start and enable; stop and disable | Enable then Start; Stop or ResetFailed then Disable. [unitmethods][src-unitmethods] | P1 |

### LOG: Journal and log investigation

**Platform/privilege:** Linux systemd journal. Journal ACLs/groups define visible records. Elevated reads need a separate capability; never assume complete visibility.

**Current Broker gap:** Journal query/tail is absent from supplied Broker baseline. Service telemetry needs typed log links.

**Native direction:** libsystemd sd-journal native match/cursor/seek/iterate/poll behind bounded typed Broker queries.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.LOG.001 | Cursor-based historical journal paging | View: Recent/earlier records; oldest cursor | — | journalctl JSON/reverse/__CURSOR; 5000 initial cap; 1000 older-page batches. [journal][src-journal], [journalpage][src-journalpage] | P0 |
| CP.SYS.LOG.002 | Live tail, pause, resume and stop | Observe: Follow logs; pause; resume by cursor; stop query | — | journalctl --follow; 8192-byte batches/300ms latency; stop closes channel. [journal][src-journal], [journalpage][src-journalpage] | P0 |
| CP.SYS.LOG.003 | Priority filtering | View: Priority-filtered records | Configure: Choose query severity | Emergency through debug inclusive filter. [journalfilters][src-journalfilters], [journal][src-journal] | P0 |
| CP.SYS.LOG.004 | Boot and time-range filters | View: Boot-scoped and range-scoped history | — | Current/previous boot; since/until; absolute/relative periods. [journalfilters][src-journalfilters], [loghelper][src-loghelper], [journal][src-journal] | P0 |
| CP.SYS.LOG.005 | Identifier, structured-field and regex search | View: Identifier/field/regex-filtered records | — | SYSLOG_IDENTIFIER and journal matches; grep support probe; verbose identifier scan pipeline. [loghelper][src-loghelper], [journalpage][src-journalpage], [journal][src-journal] | P0 |
| CP.SYS.LOG.006 | Full entry and binary-aware field details | View: Message/fields/timestamps/source | — | Cursor lookup; arbitrary sorted fields; bounded binary MESSAGE display. [logdetail][src-logdetail], [journal][src-journal] | P0 |
| CP.SYS.LOG.007 | Unit and coredump context links | View: Related system/user unit; coredump journal context | — | UNIT/USER_UNIT/COREDUMP_UNIT/_SYSTEMD_UNIT relation; coredump identifier shortcut. [logdetail][src-logdetail], [manifest][src-manifest] | P1 |
| CP.SYS.LOG.008 | Embedded logs and reproducible query context | View: Resource-scoped logs; reproducible filter context | — | Shared resource log helper; displayed filtered query. [journal][src-journal], [loghelper][src-loghelper], [unitrelations][src-unitrelations] | P0 |
| CP.SYS.LOG.009 | Journal visibility, cancellation and errors | View: Result visibility and failures<br>Observe: Close/error/cancel | — | superuser try; cancelled/exit 1 normalize to completion; other errors reject. [journal][src-journal], [journalpage][src-journalpage] | P0 |

### NET: NetworkManager connections and interfaces

**Platform/privilege:** Linux with NetworkManager; device/plugin/version-dependent fields. NetworkManager D-Bus and polkit govern read/change/secret access. No blanket root permission inferred from account groups.

**Current Broker gap:** Broker has read-only native network inventory. NetworkManager profiles, connections and configuration/actions are outside supplied current API.

**Native direction:** Typed NetworkManager public D-Bus adapter; reuse native netlink interface identity and metrics; never nmcli text parsing.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.NET.001 | Network device inventory and state | View: Type/name/MAC/MTU/state/carrier and IP information<br>Observe: Device/state/property changes | — | NetworkManager D-Bus devices/IP config; udev enrichment. [nm][src-nm], [nmsettings][src-nmsettings], [nmview][src-nmview] | P0 |
| CP.SYS.NET.002 | Saved profiles and active-connection relationships | View: Profile UUID/name/type; device membership; active profile<br>Observe: Profile/device relations | — | Settings.Connection GetSettings and ActiveConnection objects. [nmsettings][src-nmsettings], [nmops][src-nmops] | P0 |
| CP.SYS.NET.003 | Activate or disconnect connections | — | Act: Activate saved profile; connect new profile; disconnect device | ActivateConnection/AddAndActivateConnection; DeactivateConnection/Device.Disconnect. [nmops][src-nmops], [nmview][src-nmview] | P1 |
| CP.SYS.NET.004 | Connection autoconnect setting | View: Autoconnect state | Configure: Enable/disable automatic connection | connection.autoconnect through Settings.Connection.Update. [nmsettings][src-nmsettings], [nmops][src-nmops] | P1 |
| CP.SYS.NET.005 | Delete saved connection profile | — | Act: Delete saved profile | Settings.Connection.Delete. [nmops][src-nmops], [nmview][src-nmview] | P1 |
| CP.SYS.NET.006 | IPv4 addressing mode and addresses | View: IPv4 method/addresses/gateway | Configure: Set method; add/remove address/prefix; set gateway | auto/link-local/manual/shared/disabled; address-data/gateway serialization. [ip][src-ip], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.007 | IPv6 addressing mode and addresses | View: IPv6 method/addresses/gateway | Configure: Change method; edit addresses/prefixes/gateway | IPv6 method choices including automatic/DHCP-only/link-local/manual/ignore/disabled where supported. [ip][src-ip], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.008 | DNS servers and search domains | View: Profile DNS/search policy | Configure: Add/remove DNS server; set search domains; ignore automatic DNS | DNS data/address conversion; dns-search; ignore-auto-dns. [ip][src-ip], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.009 | Static routes and automatic route policy | View: Configured routes and metrics | Configure: Add/edit/remove route; ignore automatic routes | route-data destination/prefix/next-hop/metric; ignore-auto-routes. [ip][src-ip], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.010 | Assigned Ethernet MAC address | View: Configured MAC policy | Configure: Set supported assigned MAC choice/address | 802-3-ethernet.assigned-mac-address; obsolete cloned field removed. [mac][src-mac], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.011 | Ethernet MTU setting | View: Automatic/custom MTU | Configure: Set custom MTU; restore automatic MTU | 802-3-ethernet.mtu; zero means automatic. [mtu][src-mtu], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.012 | Bond creation and mode selection | View: Bond mode/member profiles | Configure: Create/edit bond; set members/mode/primary/MAC | NM bond settings; balance-rr/active-backup/balance-xor/broadcast/802.3ad/balance-tlb/balance-alb. [bond][src-bond], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.013 | Bond link monitoring | View: Monitoring mode/interval/targets | Configure: Set MII/ARP monitoring; set up/down delays and primary | Bond miimon/arp_interval/arp_ip_target/updelay/downdelay. [bond][src-bond] | P1 |
| CP.SYS.NET.014 | Team interfaces and runner/link watch | View: Runner/link watch/member config | Configure: Create/edit team; set roundrobin/activebackup/loadbalance/broadcast/LACP; configure ethtool/ARP/NSNA watch | NM team JSON runner and link_watch settings. [team][src-team], [nmsettings][src-nmsettings] | P2 |
| CP.SYS.NET.015 | Team member port settings | View: Member role parameters | Configure: Set priority/sticky; set LACP priority/key | Active-backup prio/sticky; LACP priority/key. [teamport][src-teamport] | P2 |
| CP.SYS.NET.016 | Bridge and spanning-tree configuration | View: Bridge/member/STP settings | Configure: Create/edit bridge; set STP/priority/forward delay/hello/max-age | NM bridge settings. [br][src-br], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.017 | Bridge member port behavior | View: Bridge port settings | Configure: Set path cost/priority/hairpin | bridge-port priority/path-cost/hairpin-mode. [brport][src-brport] | P1 |
| CP.SYS.NET.018 | VLAN virtual interface configuration | View: VLAN ID/parent/name | Configure: Create/edit VLAN; set ID/parent/name | NM vlan parent/id/interface-name. [vlan][src-vlan], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.019 | WireGuard interface and private-key lifecycle | View: Interface/listen port/public key and assigned addresses | Configure: Create/edit interface; provide or generate private key; set addresses/listen port | NM WireGuard settings/GetSecrets; wg genkey/pubkey helpers. [wg][src-wg], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.020 | WireGuard peer configuration | View: Public peers/endpoints/allowed IPs | Configure: Add/remove/edit peer public key/endpoint/allowed IPs | NM peers public-key/endpoint/allowed-ips; source serialization supports keepalive and preshared fields when present. [wg][src-wg], [nmsettings][src-nmsettings] | P1 |
| CP.SYS.NET.021 | Wi-Fi access-point discovery | View: SSID/signal/security/saved state; hidden count<br>Observe: AP addition/removal and active AP | Act: Request Wi-Fi scan | Wireless.RequestScan; AP properties; SSID deduplication and hidden-AP counting. [wifilist][src-wifilist], [nmops][src-nmops], [wifiops][src-wifiops] | P1 |
| CP.SYS.NET.022 | Connect saved, new or hidden Wi-Fi | View: Saved/open/secured/hidden connection availability | Act: Connect saved/open network; connect with PSK; connect hidden SSID; cancel pending connect | ActivateConnection/AddAndActivateConnection; WPA-PSK or hidden security selection; wait_connection. [wifi][src-wifi], [wifiops][src-wifiops], [nmops][src-nmops] | P1 |
| CP.SYS.NET.023 | Disconnect and forget Wi-Fi | — | Act: Disconnect Wi-Fi; forget saved network | Device.Disconnect and saved Connection.Delete. [wifiops][src-wifiops], [nmops][src-nmops] | P1 |
| CP.SYS.NET.024 | Connectivity checkpoint and rollback | View: Testing/restoring/rolled-back outcome<br>Observe: Checkpoint lifecycle | Act: Apply protected settings; roll back checkpoint; explicit retry without protection | NM CheckpointCreate/Destroy/Rollback; 7s rollback/1s settle; add/remove bypass and unknown-method fallback. [nmrollback][src-nmrollback] | P0 |

### FW: firewalld firewall administration

**Platform/privilege:** Linux with firewalld D-Bus service; service/zone API version-dependent. firewalld polkit controls visibility/mutation; reference probes org.fedoraproject.FirewallD1.all and can show read-only state.

**Current Broker gap:** Broker current network inventory has no firewall policy or mutations.

**Native direction:** Public org.fedoraproject.FirewallD1 typed zone/service/config D-Bus provider.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.FW.001 | Firewall service state and enablement | View: Installed/running/enabled/read-only state<br>Observe: Service/bus-owner changes | Act: Enable/start firewall; stop/disable firewall | Typed systemd firewalld enable/start or disable/stop. [fwops][src-fwops] | P1 |
| CP.SYS.FW.002 | Active zone inventory and interface/source assignment | View: Zone name/target/services/ports/interfaces/sources<br>Observe: Zone signals | Configure: Activate predefined zone with interfaces/sources; deactivate by removing assignments | getActiveZones/getDefaultZone/getZoneSettings2; add/removeInterface/Source and config.update. [fwmodel][src-fwmodel], [fwops][src-fwops] | P1 |
| CP.SYS.FW.003 | Allow or remove predefined services | View: Predefined services and port expansions | Configure: Allow service in zone; remove service from zone | getServiceSettings2; addService/removeService runtime and config. [fwmodel][src-fwmodel], [fwops][src-fwops] | P1 |
| CP.SYS.FW.004 | Define custom service and ports | View: TCP/UDP port/range definition | Configure: Create named custom firewall service; enable it in chosen zone | config.addService2(description, ports); reload; add service to zones. [fwops][src-fwops], [fwui][src-fwui] | P1 |
| CP.SYS.FW.005 | Edit custom service ports and description | View: Custom service definition | Configure: Edit ports/ranges/description | config.service.update2 then reload; local cached service update. [fwops][src-fwops], [fwui][src-fwui] | P1 |
| CP.SYS.FW.006 | Remove explicit zone port | View: Explicit port/protocol entries | Configure: Close explicit zone port | zone.removePort and config.zone.removePort. [fwops][src-fwops] | P1 |
| CP.SYS.FW.007 | Runtime/permanent persistence and event reconciliation | View: Runtime/permanent change results<br>Observe: Service/zone/port/source/interface updates | — | Separate runtime/config writes; Reloaded/zone signals; 300ms debounce. [fw][src-fw], [fwops][src-fwops] | P0 |

### ACC: Local accounts, groups, sessions and SSH authorization

**Platform/privilege:** Linux local account files and shadow-utils; systemd-logind for sessions. Ordinary public identity reads; secret status and other-user writes need explicit rights. Self-password/key actions differ from administrator actions.

**Current Broker gap:** Broker already resolves identity. Local account/group/session/key mutation is not in supplied API; richer login/account status needs explicit collector capability.

**Native direction:** Native NSS/public-file identity and login1 D-Bus; typed Account/Group/Session/AuthorizedKey entities; mutating provider only with reviewed distro-safe atomic account API.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.ACC.001 | Local users and UID-range classification | View: Username/UID/GID/home/shell/GECOS; regular/system classification<br>Observe: Public identity changes | — | Watch /etc/passwd,/etc/login.defs or /usr/etc/login.defs; UID_MIN/MAX. [accounts][src-accounts], [accountstatus][src-accountstatus] | P0 |
| CP.SYS.ACC.002 | Groups and primary/supplementary membership | View: Group/GID; primary and supplementary members; member counts<br>Observe: Membership changes | — | /etc/group watch plus passwd primary GID; admin-group labels. [accounts][src-accounts] | P0 |
| CP.SYS.ACC.003 | Create local user with account defaults | View: Defaults, UID/home conflicts and password-quality result | Configure: Choose login/name/UID/home/shell/initial password<br>Act: Create user/home; optional locked or forced-change state; explicit existing-home ownership takeover | useradd --create-home -s with name/comment/UID/home; chpasswd; optional lock/expire/chown. [usercreate][src-usercreate] | P1 |
| CP.SYS.ACC.004 | Delete account and optional home data | View: Account selected for deletion | Act: Delete local account; explicitly remove home/mail data | userdel with optional remove-home flag. [userdelete][src-userdelete] | P1 |
| CP.SYS.ACC.005 | Edit account display name | View: GECOS/display name | Configure: Set account display name | usermod --comment. [userdetail][src-userdetail] | P1 |
| CP.SYS.ACC.006 | Change login shell | View: Current/available shell | Configure: Set login shell | usermod --shell; /etc/shells choices. [shell][src-shell] | P1 |
| CP.SYS.ACC.007 | Change own password | — | Act: Authenticate old password; set own password | Interactive passwd PTY prompt matching; 10-second prompt timeout. [password][src-password] | P1 |
| CP.SYS.ACC.008 | Administrator password reset | — | Act: Set another local account password | chpasswd stdin username:password. [password][src-password] | P1 |
| CP.SYS.ACC.009 | Account lock and unlock | View: Password-lock status | Act: Lock account password; unlock account password | usermod --lock/--unlock; passwd status refresh. [userdetail][src-userdetail], [accountstatus][src-accountstatus] | P1 |
| CP.SYS.ACC.010 | Account expiration date | View: Account expiry | Configure: Set date; clear expiration | usermod -e date or empty date. [expire][src-expire] | P1 |
| CP.SYS.ACC.011 | Password max-age and force change | View: Password expiry/max-age | Configure: Set maximum age; remove max-age limit<br>Act: Force password change at next login | passwd -x days or -1; passwd -e. [passexpire][src-passexpire], [passreset][src-passreset] | P1 |
| CP.SYS.ACC.012 | Add/remove group membership with undo | View: Current supplementary membership | Act: Add member; remove member; explicit inverse undo | gpasswd -a/-d; consumer history tracks inverse action. [membership][src-membership] | P1 |
| CP.SYS.ACC.013 | Create group with GID | — | Configure: Choose name/GID<br>Act: Create group | groupadd name -g id. [groupcreate][src-groupcreate] | P1 |
| CP.SYS.ACC.014 | Rename group | — | Act: Rename group | groupmod --new-name. [grouprename][src-grouprename] | P1 |
| CP.SYS.ACC.015 | Delete local group | — | Act: Delete group | groupdel; optional force path in dialog. [groupdelete][src-groupdelete] | P1 |
| CP.SYS.ACC.016 | Logged-in user/session state | View: Logged-in user state excluding closing users<br>Observe: User/session lifecycle signals | — | login1 ListUsers then User.State; Manager signal subscription. [accounts][src-accounts] | P0 |
| CP.SYS.ACC.017 | Terminate all sessions for a user | — | Act: Log out user and terminate user sessions/process context | loginctl terminate-user. [sessionend][src-sessionend], [userdetail][src-userdetail] | P1 |
| CP.SYS.ACC.018 | Last login and login history | View: Last login; recent completed login records | — | lastlog2 when available; legacy lastlog/date fallback; last -n25 --time-format iso. [accountstatus][src-accountstatus], [last][src-last] | P1 |
| CP.SYS.ACC.019 | Authorized public-key inventory | View: Public key/fingerprint/algorithm/comment; invalid entries<br>Observe: Key-file changes | — | authorized_keys file watch; ssh-keygen parser helper; tags suppress stale async result. [keys][src-keys] | P1 |
| CP.SYS.ACC.020 | Add authorized public key | — | Act: Authorize supplied public key | Key validation then runuser helper creates/appends authorized_keys as owner. [keys][src-keys] | P1 |
| CP.SYS.ACC.021 | Remove authorized public key | — | Act: Revoke exact authorized key | cockpit.file.modify removes one exact matching raw line. [keys][src-keys] | P1 |

### AUTH: Authentication, privileges and native bridge semantics

**Platform/privilege:** Linux PAM/polkit/systemd; SSH transport; optional Kerberos/certificate/realmd infrastructure. Authentication establishes session principal; OS policy and explicit capability govern each administrative action.

**Current Broker gap:** Broker has identity/privilege/transport boundaries. Cockpit session-elevation, generic command and raw D-Bus surfaces must not be imported as new broad authority.

**Native direction:** Extend existing Broker identity/capability/privilege model with typed challenges and action-scoped grants; SDK carries but does not decide authorization.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.AUTH.001 | PAM login and account/session checks | View: Session principal and typed auth failure | Act: Authenticate session; change expired token if required | pam_start(cockpit), pam_authenticate, pam_acct_mgmt, expired-token conversation, setcred/open_session. [session][src-session] | P0 |
| CP.SYS.AUTH.002 | Kerberos single sign-on | — | Act: Authenticate using Kerberos context | GSSAPI accept context and local account mapping; PAM account checks. [gss][src-gss], [session][src-session] | P2 |
| CP.SYS.AUTH.003 | Certificate and smart-card login | — | Act: Authenticate through configured certificate mapping | TLS certificate files bound to Cockpit web-service cgroup v2 identity; SSSD InfoPipe FindByValidCertificate (SSSD 2.6.1+ CA validation) and mapped username; PAM account/session checks. [cert][src-cert], [session][src-session] | P2 |
| CP.SYS.AUTH.004 | SSH remote target connection and key trust | View: Unknown/changed host key; authentication-method result | Act: Establish SSH target session; explicitly accept key in consumer trust store | ferny/OpenSSH StrictHostKeyChecking=yes; unknown/changed key errors; remote cockpit-bridge stdio. [remote][src-remote] | P0 |
| CP.SYS.AUTH.005 | SSH agent identity loading | View: Loaded public identities | Act: Explicitly load/unload identity in session agent | PAM starts ssh-agent and loads keys with login secret; UI can load additional identities per auth docs. [pamssh][src-pamssh] | P2 |
| CP.SYS.AUTH.006 | Administrative access acquisition and drop | View: none/init/root or bridge privilege state; available methods<br>Observe: Privilege state changes | Act: Request elevation; answer challenge; drop privilege | cockpit.Superuser start/stop/prompt/answer; privileged bridge through configured sudo/pkexec. [super][src-super], [rootpolicy][src-rootpolicy] | P0 |
| CP.SYS.AUTH.007 | Per-service polkit authorization | View: Allowed/denied/challenge-required operation state | Act: Complete explicit authorization challenge | polkit authentication agent; >=127 socket helper; older setuid helper; systemd/NM actions use service policy. [polkit][src-polkit], [rootpolicy][src-rootpolicy] | P0 |
| CP.SYS.AUTH.008 | Required versus opportunistic privilege semantics | View: Effective privilege of request; denial<br>Observe: Provider scope changes after elevation/drop | — | superuser try uses existing elevated peer or current identity; require fails access-denied if unavailable. [super][src-super], [protocol][src-protocol] | P0 |
| CP.SYS.AUTH.009 | Domain discovery and membership | View: Joined domains; discovered realm/software support | Act: Join realm; leave realm | realmd Discover; KerberosMembership.Join; Realm.Deconfigure; IPA certificate helper for local web host. [realm][src-realm] | P2 |
| CP.SYS.AUTH.010 | Realm operation diagnostics and credential handling | Observe: Correlated domain operation diagnostics | — | Per-operation Diagnostics signal correlation; credential variant; helper receives password stdin. [realm][src-realm] | P2 |
| CP.SYS.AUTH.011 | Interactive terminal capability boundary | — | Act: Interactive user shell I/O in Cockpit reference | stream channel spawns user shell in user home/directory with PTY and process ID. [terminal][src-terminal], [protocol][src-protocol] | P2 |
| CP.SYS.AUTH.012 | Deprecated multi-host browser trust boundary | View: Additional target definitions and trust warnings | — | Host switcher SSH peers and remote page loading; docs deprecate multi-host since 322 and warn cross-host code trust. [remote][src-remote], [protocol][src-protocol], [docs](https://docs.cockpit-project.org/cockpit-guide/latest/guide/authentication.html) | P0 |
| CP.SYS.AUTH.013 | Ordered native D-Bus events and reply correlation | View: Typed metadata and reply/error context<br>Observe: Ordered provider events | — | dbus-json3; native systemd-ctypes; fair async mutex preserves metadata/notify before method reply. [dbus][src-dbus], [protocol][src-protocol] | P0 |

### UPD: Software updates, automatic updates and applications

**Platform/privilege:** Linux with compatible PackageKit backend or selected DNF5 daemon; RPM/DEB backend differences; immutable systems excluded by manifest. Package daemon/polkit controls transactions. Refresh may access repositories/network and mutate metadata; read-only page is not offline-only.

**Current Broker gap:** Broker package inventory is currently direct offline dpkg/Homebrew only. No refresh, available catalog, update plan, package write, advisory or automatic-update API exists in supplied baseline.

**Native direction:** Typed PackageKit D-Bus provider for supported Linux distros; backend-specific native provider contracts; never parse pkcon/dnf/apt text.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.UPD.001 | Available package-update inventory | View: Available update candidates and counts<br>Observe: Query/refresh state | — | PackageKit GetUpdates; Package signals with package ID/name/version/arch/summary. [pkupdates][src-pkupdates], [pkmanifest][src-pkmanifest] | P0 |
| CP.SYS.UPD.002 | Update details and advisory references | View: Changelog/description; advisory kind; bug/CVE/vendor links | — | GetUpdateDetail; update text, bug/CVE/vendor URLs; PackageKit security/info mapping. [pkdetail][src-pkdetail], [pkupdates][src-pkupdates] | P1 |
| CP.SYS.UPD.003 | Refresh package metadata and freshness | View: Last-refresh age and refresh errors | Act: Refresh repository metadata | RefreshCache(force); GetTimeSinceAction refresh-cache. [pktransaction][src-pktransaction], [pkinstall][src-pkinstall], [pkhistory][src-pkhistory] | P1 |
| CP.SYS.UPD.004 | Install all reported updates | — | Act: Commit all available update candidates | UpdatePackages with exact reported package IDs. [pkupdates][src-pkupdates], [updates][src-updates] | P1 |
| CP.SYS.UPD.005 | Install security-classified updates only | View: Security update count/subset | Act: Commit security-classified update candidates | Filter source security class then UpdatePackages subset. [pkupdates][src-pkupdates], [updates][src-updates] | P1 |
| CP.SYS.UPD.006 | Live package transaction progress and cancellation | Observe: Lock wait; phase/package/progress; final errors | Act: Request cancellation only when allowed | CreateTransaction; PropertiesChanged Percentage/Status/AllowCancel/RemainingTime/LastPackage; Package/ErrorCode/Finished; Cancel. [pktransaction][src-pktransaction], [pkupdates][src-pkupdates], [pkcontract][src-pkcontract] | P0 |
| CP.SYS.UPD.007 | Reconnect to an active update transaction | View: Existing update transaction<br>Observe: Reattach progress/outcome | — | GetTransactionList; inspect Role; watch existing update transaction after reconnect. [pkupdates][src-pkupdates], [updateui][src-updateui] | P0 |
| CP.SYS.UPD.008 | Package update history | View: Timestamp and upgraded name/version history | — | PackageKit GetOldTransactions; DNF5 History.list(upgraded only, limit 50). [pkhistory][src-pkhistory], [dnf5][src-dnf5] | P1 |
| CP.SYS.UPD.009 | Missing dependency resolution and install simulation | View: Missing/unavailable packages; dependency additions/removals; download size | Act: Resolve and simulate requested dependency plan | Resolve; simulated InstallPackages; GetDetails sizes; missing/unavailable/extra/remove names. [pkplan][src-pkplan], [pkcontract][src-pkcontract] | P0 |
| CP.SYS.UPD.010 | Install or remove discovered administration applications | View: Installed/available app state | Act: Install selected addon; remove selected addon package | App pkgname install; installed metainfo owning-package lookup; RemovePackages; reload bridge packages. [appactions][src-appactions], [pkinstall][src-pkinstall] | P1 |
| CP.SYS.UPD.011 | AppStream administration-component catalog | View: App ID/package/name/summary/description/URLs/installed state/launchable | — | Local XML/XML.gz swcatalog/app-info/metainfo; require cockpit-manifest launchable and catalog pkgname. [appstream][src-appstream], [appmanifest][src-appmanifest] | P1 |
| CP.SYS.UPD.012 | AppStream catalog change observation | Observe: Component install/remove/catalog changes | — | Nonrecursive inotify; handle missing/recreated directories; merge installed and catalog components. [appwatch][src-appwatch], [appstream][src-appstream] | P1 |
| CP.SYS.UPD.013 | DNF4 automatic updates policy | View: Installed/enabled/type and recognized schedule | Configure: Enable/disable automatic install; select security/all | dnf-automatic config and timers; security/default upgrade_type; reboot when-needed or old-dnf fallback. [autodnf4][src-autodnf4] | P2 |
| CP.SYS.UPD.014 | DNF5 automatic updates policy | View: Installed/enabled/security-or-all state | Configure: Enable/disable DNF5 automatic updates | dnf5-plugin-automatic; /etc/dnf/dnf5-plugins/automatic.conf; dnf5-automatic.timer; apply_updates/upgrade_type/reboot. [autodnf5][src-autodnf5] | P2 |
| CP.SYS.UPD.015 | Automatic-update schedule and customization limits | View: Recognized schedule or custom unsupported state | Configure: Choose daily/weekday/time; restore packaged schedule | Daily/weekday time; owned timer drop-in; only known calendar expressions editable; apt backend returns unsupported. [autoschedule][src-autoschedule], [autodnf4][src-autodnf4], [autodnf5][src-autodnf5] | P2 |
| CP.SYS.UPD.016 | Post-update restart and reboot requirements | View: Daemons to restart; manually restarted programs; packages needing reboot | — | Python tracer module; fallback dnf needs-restarting --exclude-services/--services/--reboothint. [updates][src-updates], [updateui][src-updateui] | P1 |
| CP.SYS.UPD.017 | Restart affected services after update | View: Affected service list; failed restart details | Act: Restart affected services | systemctl restart for listed daemons; Promise.all; failure triggers needs-restart reconciliation. [restarts][src-restarts] | P1 |
| CP.SYS.UPD.018 | Optional reboot after successful update | — | Configure: Choose reboot-after-success<br>Act: Reboot after successful transaction | Apply-updates rebootAfterSuccess switch; shutdown --reboot now after success. [updateui][src-updateui], [updates][src-updates] | P1 |
| CP.SYS.UPD.019 | Kernel live-patch availability and enablement | View: Loaded/installed patches; current/future kernel policy; missing/unavailable packages | Configure: Enable for current or future kernels; disable automatic kpatch | kpatch/kpatch-dnf/package availability; kernel-specific patch package; dnf kpatch auto/manual; kpatch.service; kpatch list. [kpatch][src-kpatch] | P2 |
| CP.SYS.UPD.020 | DNF5 daemon adapter and limited continuity | View: Backend/candidate/advisory/history state<br>Observe: Download/verification/transaction signals; lockfile presence | Act: Typed DNF5 transaction | org.rpm.dnf.v0 sessions/Goal resolve/do_transaction; weighted signal phases; no cancel; 5.4+ rpmtransaction.lock best-effort reattach. [pkmanager][src-pkmanager], [dnf5][src-dnf5], [updates][src-updates] | P2 |
| CP.SYS.UPD.021 | Backend capability and immutable-system gating | View: Available backend; unsupported immutable state; missing service | — | Manifest excludes /sysroot/ostree; helper rejects read-only /usr; daemon presence/version tests. [pkmanifest][src-pkmanifest], [appmanifest][src-appmanifest], [pkmanager][src-pkmanager], [autodnf5][src-autodnf5] | P0 |

### OS: Optional official OSTree operating-system updates

**Platform/privilege:** Linux with rpm-ostree and /sysroot/ostree; optional OSTree backend/version features. rpm-ostree/OSTree system update policy; most mutation requires administrator rights.

**Current Broker gap:** No rpm-ostree deployment, rebase or rollback API exists in supplied Broker package baseline.

**Native direction:** Typed org.projectatomic.rpmostree1 D-Bus provider; optional native libostree for inspected repository/deployment operations.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.OS.001 | Deployment and signature inventory | View: Booted/default/rollback/staged/pinned deployments; checksum/origin/version; signature validity/expiry<br>Observe: Sysroot deployment changes | — | rpm-ostree Sysroot.Deployments and OS properties; signature validity/expiry/fingerprint metadata. [osmanifest][src-osmanifest], [osclient][src-osclient], [ossigs][src-ossigs] | P1 |
| CP.SYS.OS.002 | Deployment package inventory and differences | View: Added/removed/upgraded/downgraded package differences | — | rpm -qa for booted; GetDeploymentsRpmDiff/GetCachedUpdateRpmDiff/GetCachedRebaseRpmDiff. [osclient][src-osclient] | P1 |
| CP.SYS.OS.003 | Check updates or candidate rebase differences | View: Candidate deployment/diff | Act: Refresh update/rebase metadata | DownloadUpdateRpmDiff/DownloadRebaseRpmDiff transaction then cached diff. [oscheck][src-oscheck] | P1 |
| CP.SYS.OS.004 | Deploy selected upgrade and reboot | — | Act: Deploy selected revision; reboot | OS.Deploy(checksum, reboot=true). [osdeploy][src-osdeploy] | P1 |
| CP.SYS.OS.005 | Rollback operating-system deployment | — | Act: Select rollback deployment; reboot | OS.Rollback(reboot=true). [osdeploy][src-osdeploy] | P1 |
| CP.SYS.OS.006 | Rebase to selected origin and revision | — | Act: Rebase branch/origin/revision; reboot | OS.Rebase(options with revision/reboot, origin, packages). [osdeploy][src-osdeploy], [oscheck][src-oscheck] | P1 |
| CP.SYS.OS.007 | Pin, unpin or undeploy retained deployment | — | Configure: Pin/unpin retention<br>Act: Delete noncurrent deployment | ostree admin pin --unpin or pin; ostree admin undeploy; current/staged UI constraints. [ospin][src-ospin] | P1 |
| CP.SYS.OS.008 | Clean caches and retained deployment classes | — | Act: Clean temporary files; clean repo metadata; remove pending/rollback class explicitly | OS.Cleanup flags base/repomd/pending-deploy/rollback-deploy. [oscleanup][src-oscleanup] | P1 |
| CP.SYS.OS.009 | Reset package layers and overrides | — | Act: Remove layers; reset overrides | UpdateDeployment with reset flags for overlays/overrides. [osreset][src-osreset] | P1 |
| CP.SYS.OS.010 | OSTree remotes, branches and trust configuration | View: Configured remotes/branches/URL/verification policy | Configure: Add/delete remote; change URL/verification; import public signing key | ostree remote list/refs/add/delete/gpg-import; remote config URL/gpg-verify edits. [osremotes][src-osremotes] | P1 |
| CP.SYS.OS.011 | Asynchronous OS transaction events | Observe: Transaction messages; terminal success/failure; deployment reconciliation | — | OS method returns private transaction D-Bus address; subscribe Message/DownloadProgress/Finished then Start. [ostrans][src-ostrans] | P1 |

### DIAG: Diagnostics, SELinux and kernel dumps

**Platform/privilege:** Linux; each addon gated by installed sos/SELinux/kexec and distro config support. Most collection, policy, crash and artifact operations require explicit elevated access; reporting output may contain secrets.

**Current Broker gap:** No sos/SELinux/kdump action surface exists in supplied current Broker API. Existing host/services collectors can supply read-only prerequisite state.

**Native direction:** Read-only typed kernel/service/config state first; libselinux/libsemanage or existing setroubleshoot D-Bus for verified native operations; no generic script provider.

| ID | Feature | View / observe | Configure / mutate | Reference bridge and source | Priority |
|---|---|---|---|---|---|
| CP.SYS.DIAG.001 | Diagnostic report catalog | View: Local report name/date; encrypted/obfuscated flags<br>Observe: Report-directory changes | — | Determine configured report directory; fsinfo entries/mtime/type; parse sos archive names. [sos][src-sos], [sosmanifest][src-sosmanifest] | P1 |
| CP.SYS.DIAG.002 | Run diagnostic collection with progress and stop | Observe: Plugin-derived heuristic progress; retained failure output | Act: Create report; stop collection | sos report --batch PTY; stdout regex plugin progress; task.close(cancelled). [sos][src-sos], [sosops][src-sosops] | P2 |
| CP.SYS.DIAG.003 | Diagnostic report encryption and obfuscation | — | Configure: Choose label/encryption/obfuscation/verbosity before run | sos --encrypt with SOSENCRYPTPASS environment; --clean obfuscation; optional label/verbose. [sosops][src-sosops] | P2 |
| CP.SYS.DIAG.004 | Download or delete diagnostic artifact | View: Explicit report content download | Act: Delete selected report and sidecars | Privileged fsread1 download; remove archive and .asc/.gpg/.md5/.sha256 sidecars. [sosops][src-sosops] | P1 |
| CP.SYS.DIAG.005 | SELinux status and configured/runtime mode | View: Enabled; runtime enforcing; configured boot mode<br>Observe: Status refresh | — | sestatus text polling every 10s; visibility-aware polling. [selinux][src-selinux], [selinuxmanifest][src-selinuxmanifest] | P1 |
| CP.SYS.DIAG.006 | Change runtime SELinux enforcing mode | — | Act: Set enforcing; set permissive | setenforce 1 or 0. [selinuxexport][src-selinuxexport] | P1 |
| CP.SYS.DIAG.007 | Local SELinux modifications and automation export | View: Local policy modifications; export shell/Ansible representation | — | semanage export; boolean --list -C; generate shell/Ansible snippets including other local types. [selinuxexport][src-selinuxexport] | P1 |
| CP.SYS.DIAG.008 | SELinux AVC alerts and analysis | View: Summary; first/last seen; count; audit events; suggested fixes<br>Observe: New alert notification | — | Setroubleshootd D-Bus start/get_all_alerts/get_all_alerts_since/get_alert and alert signals. [avc][src-avc] | P1 |
| CP.SYS.DIAG.009 | Apply selected SELinux solution | — | Act: Apply identified analysis fix; show success/failure/output | SetroubleshootFixit.run_fix or arbitrary suggested command via cockpit.script; refresh modifications. [avc][src-avc], [fix][src-fix] | P2 |
| CP.SYS.DIAG.010 | Dismiss SELinux alerts | — | Act: Dismiss selected alert records | delete_alert if service supports it; global alert database deletion. [avc][src-avc] | P1 |
| CP.SYS.DIAG.011 | Kernel dump status and reserved-memory readiness | View: Installed/enabled/running; crashkernel reservation and target readiness<br>Observe: Service/config changes | — | kdump.service; /proc/cmdline crashkernel; kernel reserved memory; /etc/kdump.conf or SUSE sysconfig fallback. [kdump][src-kdump], [kdumpmem][src-kdumpmem], [kdumpmanifest][src-kdumpmanifest] | P1 |
| CP.SYS.DIAG.012 | Enable or disable crash capture service | — | Act: Enable/start kdump; stop/disable kdump | Concurrent enable/start or stop/disable kdump.service. [kdump][src-kdump] | P1 |
| CP.SYS.DIAG.013 | Configure crash dump destination | View: Current target/path/server/export/key-path and unsupported target state | Configure: Set local path; NFS server/export/path; SSH server/path/key reference | Read local/NFS/SSH/raw/mount and SUSE schemes; UI edits only supported local/NFS/SSH destinations; config write then restart. [kdumpconfig][src-kdumpconfig], [kdumpsuse][src-kdumpsuse], [kdumpui][src-kdumpui] | P1 |
| CP.SYS.DIAG.014 | Crash dump compression and collector settings | View: Compression capability/enabled; collector config | Configure: Enable/disable supported compression | makedumpfile -c conditional compression; SSH flatten -F; SUSE KDUMP_DUMPFORMAT. [kdumpconfig][src-kdumpconfig], [kdumpsuse][src-kdumpsuse] | P1 |
| CP.SYS.DIAG.015 | Crash dump config and automation export | View: Reviewable generated config; automation representation | — | Config generator and supported target Ansible representation. [kdumpexport][src-kdumpexport], [kdump][src-kdump] | P1 |
| CP.SYS.DIAG.016 | Crash dump target validation | View: Syntax/readiness errors; restart failure journal | Act: Explicitly probe local destination writability | Local validation creates/removes mktemp file; NFS/SSH checks mostly field validation; restart errors include kdumpctl journal. [kdump][src-kdump], [kdumpwrite][src-kdumpwrite] | P1 |
| CP.SYS.DIAG.017 | Deliberate kernel crash test | — | Act: Crash kernel to test configured dump path | sync; write 1 to /proc/sys/kernel/sysrq; write c to /proc/sysrq-trigger. [kdumptest][src-kdumptest], [kdump][src-kdump] | P2 |

## Native implementation options and stability

These options are designs, not newly enabled Broker features. Keep existing native collectors and typed service actions; add missing domain records rather than a second command/transport convention. A capability must state installed provider, supported methods, platform/version, read scope, write scope, authorization requirement and unavailable reason. An absent provider must never trigger installation, shell execution or silent privileged fallback.

| Domain | Preferred native path | Public/stable boundary and constraints | Broker / SDK / consumer split |
|---|---|---|---|
| Host identity/time/power | Direct bounded procfs/sysfs/os-release reads; hostname1, timedate1 and login1 D-Bus | Public systemd interfaces; introspect optional methods/properties on deployed version. Latest systemd docs inspected identify version 262; that does not set target minimum version. Hostnamed dynamic/transient names can change outside daemon signals. [API][src-nativehostnamed]. | Broker owns source/trust/clock metadata and typed actions; SDK preserves capability/partial-field state; Console/IDE render identity and impact preview. |
| Unit inventory/action/jobs | Existing systemd provider extended with manager list APIs, targeted properties, JobRemoved and provider-owner tracking | Public D-Bus is preferable to systemctl output. Selected typed verbs only; do not export all Manager methods. New APIs such as PIDFD lookup require introspection, not an assumed minimum. [API][src-nativesystemd]. | Broker canonicalizes unit/scope and job result; SDK joins events; consumers show states/graphs. Fleet restart ordering stays in orchestrator. |
| Journal | libsystemd sd-journal cursor/match/seek/read/poll APIs | Documented native API: fd/process/wait added in systemd 187, events/timeout in 201. Journal object is single-thread-at-a-time, not freely concurrent. Rotation yields INVALIDATE; honor timeout because fd notification can be unreliable on network filesystems. [API][src-nativejournal]. | Broker owns native reader lifetime, access scope and bounded queues; SDK owns cursor pagination/reconstruction; consumers own filters/pause/display. No CLI parsing. |
| Live metrics | Reuse existing native host/process/network sampling; direct cgroup/sysfs data | Kernel files have field/unit/version differences. Do not parse ps/top/lscpu/udevadm for the hot path. Expensive per-process I/O attribution is a separately advertised tier. [Sampler][src-cgroup]. | Broker emits raw typed samples; SDK optionally computes rates/resampling with validity; consumers render charts. |
| History | Optional libpcp PMAPI against existing local archives or local contexts | Cockpit uses Python ctypes wrapper; native Go integration can call public libpcp via a reviewed narrow binding. PCP <7 and >=7 interpolation signatures differ in reference. No dependency or network daemon becomes mandatory for live metrics. [Bridge][src-pcpcompat], [PCP][src-nativepcp]. | Broker provider reads archives; SDK uses common time-series/cursor envelope; no mandatory new fleet metrics database. |
| NetworkManager | Public D-Bus over one native Go connection; link to existing netlink interface IDs | Device, saved profile and active connection are separate. Optional GetSecrets, Wi-Fi/WireGuard/team and checkpoint support are capability-tested. Use profile UUID, never object path alone across daemon restart. [API][src-nativenm]. | Broker owns settings normalization, secrets and native checkpoint; SDK tracks transaction/view generations; consumers present exact diff and management-path warning. |
| firewalld | Public FirewallD1 zone/service/config D-Bus | Version-test getZoneSettings2/getServiceSettings2/update2. Runtime/permanent calls are separate operations. No general NAT/rich-rule editor is evidenced in this core slice. [Source][src-fwops]. | Broker returns both persistence results and reload impact; SDK preserves partial outcome; consumers never hide a runtime-only success. |
| Local accounts and keys | Native NSS/public-file identity; login1 for sessions; native SSH authorized-key parser and owner-scoped atomic file operations; PAM conversation for own password | NSS is not a portable account-write API. Cockpit itself uses shadow-utils. A safe cross-distro native replacement for every useradd/usermod/groupadd action was not established here. Do not hand-edit shadow or claim PAM can create arbitrary accounts. [Source][src-usercreate], [password][src-password]. | Read model is implementable with existing Broker identity; mutation remains unavailable until a specific reviewed native account provider supplies locking, policy, ownership and password semantics. This is an explicit capability limit, not a shell fallback. |
| PackageKit / DNF5 | Typed public daemon transactions; preserve backend-native identifiers | PackageKit supports existing backend semantics, not arbitrary APT/RPM parity. DNF5 v0 is version-sensitive and source reattach is partial; introspect every supported operation. Metadata refresh is an explicit network/cache mutation. [PackageKit][src-pktransaction], [DNF5][src-dnf5]. | Broker owns provider/locks/plan and commit; SDK owns bounded progress/state reconstruction; consumers select reviewed plan. Native-package research owns alternate package ecosystems. |
| Automatic updates, kpatch, boot/crypto policy | Typed read-only config/service/kernel state first; exact distro-native config transaction only where ownership and version rules are understood | No generic public D-Bus equivalent for the whole command chain was demonstrated. Custom configuration must remain visible, not overwritten. Boot changes require recovery/reboot contract. [Automation][src-autodnf5], [crypto][src-crypto], [SMT][src-smt]. | Broker only advertises verified operations; orchestrator owns maintenance windows, restart budgets and rollouts. No new command waiver. |
| OSTree | rpm-ostree OS/Sysroot/Transaction D-Bus; optional libostree for verified repository operations | Deploy/rollback/rebase produce transactions and optionally reboot. Pin/undeploy reference uses CLI; a libostree equivalent needs semantic verification before advertisement. [Client][src-ostrans], [pin][src-ospin]. | Broker model separates booted/default/staged/rollback. SDK reconciles across planned reboot. Orchestrator handles staged fleet updates, never Broker hidden fan-out. |
| SELinux | libselinux runtime status/setenforce; reviewed libsemanage local-policy enumeration; setroubleshoot D-Bus | security_getenforce/setenforce have documented values/error semantics. Exact optional policy-edit functions and local store locking need provider design; root shell suggestions are not native typed fixes. [Native API][src-nativeselinux], [reference fixes][src-fix]. | Broker returns typed AVC analysis and policy diff; consumer reviews; policy action is explicit and auditable. No automatic permissive fallback. |
| sos / kdump | Native metadata/config/service/kernel readiness and artifact handles; native SysRq exists but stays break-glass only | Inspected sos explicitly lacks structured progress API and scrapes text. No verified all-native sos collection equivalent is established. Kdump paths/config vary; generic core_collector shell text must not become Broker input. [SOS][src-sos], [kdump][src-kdumpconfig]. | Broker can add safe read/preview entities. Collection, secret export and crash each require distinct verified provider/capability; current native-only policy means unsupported write paths remain unavailable. |

### Keep process detail distinct from service administration

Current core metrics provide top cgroup services/users/containers, not verified process-tree signal/renice parity. Existing Broker process snapshots are a stronger starting point for a typed Process-to-Cgroup-to-Unit relation. Add UID/session/unit/cgroup cross-links, executable identity and source visibility without re-running process lists for each consumer. Any future signal action must target boot ID + PID + start time, ideally a pidfd after identity validation. Signal/renice capability is a Broker proposal, **not attributed to Cockpit core here**. The official applications index labels Cockpit Top as third-party; its advertised process operations were not source-audited in this slice.

## Shared data entity and relationship model

Typed records should carry target identity, boot ID where relevant, provider generation, observed timestamp, native ID, source and visibility. Optional value is distinct from zero/empty, unavailable and denied. Do not create an unrestricted property bag merely because D-Bus variants or journal fields exist.

| Entity | Stable key and useful fields | Relationships |
|---|---|---|
| TargetIdentity | Existing Broker target/trust identity; OS ID/version; machine-id observation; selected authority | Owns boot epochs and provider capabilities; hostname is label only. |
| BootEpoch / ClockMapping | Target + native boot ID; monotonic/realtime sample pair; uncertainty/clock-step generation | Connects process lifetimes, journal boot, metrics and planned reboot. |
| HostConfiguration | Static/pretty/transient hostname; timezone; NTP provider/enabled/synchronized; managed fragment revision | Belongs to target; changes create typed ActionRecord and config result. |
| HardwareComponent | Source-native location/slot/device ID plus boot; vendor/model/type, optional serial and unit-aware capacity | Parent chassis/board; CPU/NUMA/memory/PCI relationships; no stable serial assumption. |
| MetricDescriptor / Series | Provider + metric name + stable instance ID; unit, counter/gauge, semantic/source version, cadence | Instance links to interface/device/unit/cgroup; raw descriptor separate from display label. |
| MetricSample / Coverage | Series + boot/provider/schema generation + sequence/time; value/validity/reset/gap; archive range coverage | Journal/boot correlation is typed time link, not string search or inferred causality. |
| Unit | Target + manager scope + canonical unit name; aliases, load/active/sub/file states, fragment revision, conditions | Requires/Wants/After/etc typed edges; activates/is-activated-by; owns job and cgroup references. |
| SystemdJob | Provider-owner generation + job native ID/path; unit/verb/state/result and accepted/completed times | Correlates ActionRecord to final unit observation; path alone is not globally stable. |
| TimerSchedule | Unit ID; monotonic/calendar expressions; zone; last/next trigger and supported-editability provenance | Triggers service; managed paired files are owned config artifacts, not generic command strings. |
| Process / Cgroup | Existing boot+PID+start identity; cgroup hierarchy/path/generation; UID/session; resource counters | Process belongs to session/cgroup; cgroup maps to unit/user/container where evidence exists. |
| JournalEntry / QueryCursor | Target + journal boot/cursor and native timestamps; selected typed fields plus bounded raw multivalue fields | Unit/process/session/coredump links; query cursor has visibility and source-generation context. |
| NetworkDevice | Target + namespace + ifindex/generation; NM object association; address/MTU/carrier/type | Has saved profile bindings and active connection; metrics are keyed to native link lifetime. |
| ConnectionProfile / ActiveConnection | UUID + config revision versus provider-owned activation ID/state; secret references excluded from public settings | Parent/member/port/VLAN/peer links; a profile can outlive a device or activation. |
| NetworkCheckpoint | Target + provider generation + checkpoint object; devices, deadline, native support and rollback result | Attached to exact action/diff; client disconnect does not remove rollback deadline. |
| FirewallZone / ServiceDefinition | Target + zone/service ID + runtime/permanent generation; interfaces/sources/ports/protocols | Zone permits service; service expands to ports and can affect several zones. |
| Account / Group / Session | Target + UID/GID with observed name/revision; logind session ID and principal; account origin/local-vs-NSS | Primary vs supplementary membership; sessions own processes; admin label is not authority. |
| AuthorizedKey / HostKey / SigningKey | Explicit distinct key kinds; public algorithm+fingerprint, owner/purpose/source revision; no private data | Authorizes account, authenticates host or trusts repository respectively; never conflate kinds. |
| PackageCandidate / Advisory | Backend-native package ID/version/arch/repository; cached/refresh provenance; vendor advisory kind/references | Installed inventory relation; dependency plan; restart requirement; not vulnerability result unless separately scanned. |
| PackagePlan / Transaction | Plan ID + inventory/repo/config generation; requested/added/removed items and bytes; native transaction path | Links to progress, package effects and post-update unit/reboot actions; plan is not commit. |
| Deployment | OS name+checksum+origin; booted/default/staged/rollback/pinned flags and signature state | Package diff, remote trust and ActionRecord; mutable list index is not resource identity. |
| DiagnosticArtifact / Run | Owned artifact handle+inode/file revision; generator/provider, size/date/encryption/obfuscation; run phase/errors | Collection, export/read and deletion have separate capabilities; raw report never enters general history. |
| SELinuxAlert / PolicyChange | Provider alert ID; audit references, count/times, analysis ID and vetted proposed diff | Dismissal is database action; remediation is policy action; neither implies the other. |
| Capability / PrivilegeGrant / ActionRecord | Principal + target + operation/resource scope + validity/generation; challenge state; action ID/outcome | Authorization precedes commit; grant revocation invalidates streams; SDK transports without creating authority. |

## Observation, asynchronous progress and continuity contract

Reuse Broker's typed transport and existing bounded history/backpressure work. Do not add Cockpit JSON channels, raw D-Bus forwarding or a parallel stream subsystem.

1. **Snapshot then deltas:** attach provider event subscription before snapshot acquisition; buffer a bounded event window; emit snapshot identity and completion watermark. If ordering cannot be proven or buffer overflows, mark reset-required and resnapshot. Do not claim a gap-free initial state from two unsynchronized reads.
2. **Provider generation:** D-Bus NameOwnerChanged invalidates object paths, cached capabilities and in-flight assumptions. Bind queued deltas, systemd jobs and package transactions to the old owner generation. Reattach only to a verified matching provider/native transaction.
3. **Envelope:** target/trust identity, boot epoch, provider/schema/privilege generation, stream sequence, monotonic and realtime observation, operation correlation, visibility and loss/reset marker. SDK reconstructs immutable consumer views from bounded batches without per-event full-map copies.
4. **Metric correctness:** separate raw counters and rates; initial sample, counter reset, CPU hotplug, interface reuse and clock step create explicit validity transitions. Historical interpolation is labeled; no fabricated zero-filling over outage or collection gaps.
5. **Journal correctness:** opaque cursor seek can fail after rotation/vacuum or visibility change. Report lost-cursor and requested/returned range. Native INVALIDATE means files changed, not necessarily append-only. Resume/deduplicate using native cursor within the correct boot/source scope. [Journal notification API][src-nativejournal].
6. **Action states:** planned → awaiting-authorization → accepted → queued/running → succeeded/failed/cancelled/partially-applied/outcome-unknown. Transport closure is observation loss, not transaction failure. Successful method reply is accepted operation, not necessarily healthy final resource.
7. **Progress:** optional percentage plus exact source phase/package/plugin, bytes if supplied, wait-for-lock state and final errors. Unknown progress stays indeterminate. Source-derived percentages such as DNF5 weighted phases and sos regex remain clearly heuristic, never native precision claims.
8. **Cancellation:** detach observation, cancel client request, request native operation cancellation and rollback are distinct verbs. Advertise native cancellation only when supported and allowed in current phase. Return cancellation-request result and eventual operation outcome separately.
9. **Slow consumers:** bound message count and bytes. Metrics may coalesce with explicit lost-sample range; action terminal results and authorization decisions need retained delivery or a typed continuity gap. Do not buffer unlimited journal/report output. Cancellation closes resources and drains already-accepted terminal records in documented order.
10. **Reboot:** persist a bounded nonsecret action receipt before requested reboot. A disconnect is expected but not success. SDK/orchestrator verifies trusted target, changed boot epoch and desired deployment/service state on reconnect. No hidden reconnect loop that broadens authority.

| Provider | Native progress / final evidence | Cancel / detach boundary | Recovery and partial outcome |
|---|---|---|---|
| Systemd | Job path, JobRemoved result, unit properties; daemon Reloading | CancelJob only when supported/authorized and explicitly requested; watch close only detaches | Re-list unit/runtime/file state after owner change; never replay accepted restart blindly. |
| NetworkManager | Device/active-connection state; checkpoint deadline and rollback map | Pending connect may be cancelled and newly created profile cleaned; profile cleanup can fail | Keep checkpoint server-side. Timeout rollback and deletion are separate effects. Source bypass gaps must be explicit. |
| firewalld | Runtime and permanent call outcomes plus service/zone signals | In-flight method may finish after client timeout; no universal transaction Cancel | Read both generations and report divergence. Reload can discard unrelated runtime state. |
| PackageKit | Subscribe before method; Package/PropertiesChanged/ErrorCode/Finished; existing transaction Role | Cancel only if AllowCancel; can become noncancellable during commit | Reattach transaction if still present, otherwise reconcile history/inventory without guessing cause. |
| DNF5 | Session signals and Goal result; reference lockfile detects only transaction phase | Pinned source advertises null cancel | External download can be invisible. Lockfile removal does not prove success; expose unknown until native/history reconciliation. |
| rpm-ostree | Returned private bus address, Message/DownloadProgress/Finished; Sysroot changes | Inspected UI does not establish cancellation | Validate private address belongs to expected daemon/action; reconcile booted/staged/default checksum. |
| sos | Reference PTY text and plugin-count heuristic; process exit | Stop process is not rollback; children/artifact cleanup need verified provider semantics | Retain bounded redacted error detail. Do not infer privacy from --clean or completion from 100% heuristic. |
| realmd/SELinux | Operation-correlated diagnostics or vetted fix result; policy/account state | No generic cancel claim without verified backend support | Join/deconfigure/fix can partially alter state. Report actual effects, not dialog closure. |

## Authorization, rollback and idempotency

- **Authority belongs to Broker and native policy, not SDK or GUI.** Keep view/observe/configure/mutate separate and scope grants to exact target, principal, resource and verb. Existing remote SDK empty authority remains unchanged. Never copy Cockpit's ambient session-wide root bridge or infer host mutation rights from local target defaults.
- **Challenge is typed and secret-safe.** Carry action ID, policy action, target identity and prompt metadata separately from secret answer. Secrets must not appear in process arguments, environment collection, generic logs, histories or exported error transcripts. A privilege downgrade closes elevated readers, invalidates cached visibility and prevents replay of old grants.
- **Preview is descriptive, not authority.** Configuration previews show effective and owned layers, unknown/custom directives, expected revisions, side effects, planned disconnect/reboot and scope of rollback. A plan becomes invalid when inventory, repository, config or native provider generation changes.
- **Idempotency has limits.** Store a bounded action receipt with client idempotency key and normalized typed request digest, excluding secrets. Repeated request returns receipt/status, not another reboot/restart/package commit. A timeout after acceptance yields outcome-unknown until reconciliation. Desired-state configuration may be repeatable; imperative actions are not blindly retryable.
- **Config rollback is narrow.** For MOTD, authorized keys and owned timer/NTP fragments, use expected revision, no-follow owner-checked handles, atomic replace and directory durability. Multi-file updates need staged validation and per-file outcome; if a later stage fails, restore only unchanged files still owned by that action. Never overwrite another administrator's concurrent fix.
- **Network rollback uses native semantics.** Require checkpoint support for protected disruptive actions or deny by default. Any explicit unprotected action is a distinct policy-approved operation, never a hidden fallback. A successful method call or local transport ping is not sufficient proof of future reachability.
- **Package rollback is not portable.** PackageKit cancellation does not undo scripts or installed packages. OSTree deployment rollback changes OS deployment, not application data. Do not promise transactional recovery without verified backend and data-state coverage.
- **Account safety:** lock password is not revoke SSH keys or end sessions. Group deletion can orphan name-based policy; user deletion/home removal are separate effects. Protect last administrator and current management principal using effective policy, not a hardcoded wheel label.
- **Diagnostic safety:** report name/metadata, report content, export, deletion, collection and forced crash each have separate access rights. A collection run stays local by default. Obfuscation/encryption flags are not proof of absence of secrets. Never auto-upload or crash to diagnose outage.
- **Audit:** retain actor, resource, plan revision, native authorization path, applied effects, terminal result and uncertainty. Do not audit secret values, full report contents or entire environment. Keep retention bounded and explicit.

## Prioritized Broker/SDK improvement plan

| Priority | Feature improvement | Native deliverable and user-visible value | Explicit exclusion |
|---|---|---|---|
| P0 | Rich unit/host/metrics relationships | Extend current host/process/network/service model with boot/provider/scope IDs, unit edges, timer/listener state and cgroup links. One SDK model serves Console and IDE. | No new collector subprocess convention, package writes or general scheduler shell. |
| P0 | Journal investigation | Native bounded query/tail/cursor API, typed visibility/loss/cancel, unit/process/log correlation. This closes a large Cockpit information gap. | No unrestricted journalctl command passthrough or full-log upload. |
| P0 | Native asynchronous action lifecycle | Accepted versus completed/healthy, job correlation, privilege generation, reconnect reconciliation and typed unknown/partial outcomes. Build on existing action/backpressure infrastructure. | No blind restart/reboot retry and no SDK-created authorization. |
| P0 | Read-only configuration/capability inventory | Discover NetworkManager/firewalld/provider availability, profile/runtime/persistent distinctions, package backend/refresh age and diagnostics readiness without changing system. | No network refresh, installs, service enablement or write probes during view. |
| P0 | Reviewed package-plan and update evidence model | Separate offline installed inventory, available candidates/advisories, stale metadata, resolve/simulate plan and commit identity. Shared with package and vulnerability research. | No claim that vendor update classification is vulnerability scanning; no new active package API in this research. |
| P1 | Safe native network/firewall interactions | Typed connection diff/checkpoint/confirm, explicit secret references, runtime/permanent firewall outcomes, management-path protection. | No unprotected silent checkpoint fallback, generic D-Bus calls or automatic firewall opening. |
| P1 | Existing PCP archive reader | Optional local native PMAPI provider using common metrics schema, bounded range paging and gap/boot correlation. Live metrics remain native and independent. | No auto-install/start PCP and no new default metrics-sharing port. |
| P1 | Typed host configuration and planned power | Hostname/time/NTP owned-fragment previews and explicit power actions through native systemd services. | No incidental clock edits or automatic reboot from a read view. |
| P1 | Owner-scoped keys and schedules | Reusable typed config transaction semantics for public SSH authorization and Broker-owned schedules; preserve unknown external files read-only. | No private-key reading, arbitrary shell job strings, lossy rewrite of administrator units or account-database hand edits. |
| P1 | Diagnostics/SELinux read model | Local artifact metadata, AVC analysis, enforcing/config distinction, kdump reserve/service/config status and export previews. | No report collection, root fix scripts, remote data export or crash tests by default. |
| P2 | Native high-consequence/provider-specific actions | Add only individually verified native account, automatic-update, kpatch/boot/crypto, sos, OSTree-retention or policy-change capabilities after API/safety gates in this document are satisfied. | No generic CLI wrapper or new waiver to manufacture feature parity. |
| P2 | Optional vendor integrations | Local status/source visibility; explicit external-data contract belongs to separate integrator/orchestrator. | No inherited vendor registration or inventory-upload side effect. |

This plan is complete at research scope: the action catalogue names what exists, how it works, what the current baseline lacks, and where a verified native path is or is not established. It intentionally does not implement capabilities, activate providers or narrow safety gates to create apparent parity.

## Evidence and uncertainty limits

- Findings describe pinned public source and official documentation, not an installed Cockpit instance or OS runtime proof. No feature action, scan, build, test, benchmark or system mutation was performed.
- Source presence is not universal distro packaging or API support. Manifest, distro package, daemon/plugin, kernel, policy, principal and version all participate in availability.
- Rolling docs can lag current source; the firewall and chrony discrepancies are explicitly reconciled above. Native provider contracts must preserve unavailable, denied, partial and custom-configuration cases rather than infer unsupported from one missing file.
- Third-party/vendor-index descriptions were used only to classify ownership and prevent misattribution. Their advertised deeper functions and licenses were not audited in this slice.
- Source timing/cadence/limits are reference implementation choices, **not measurements or Broker benchmarks**. Existing local process/Homebrew/launchd fixtures are outside this catalogue and are not reused as performance claims.
- Account database mutation, all-native sos collection and some distro boot/crypto/kpatch operations lack a verified full native replacement in this evidence set. This is stated as an integration constraint; no subprocess or fake no-op is proposed as a native substitute.

## Source reference index

Pinned source links below correspond to feature-table labels. External native API links are rolling official/upstream documentation read on the research date.

[src-accounts]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/users.js#L40-L175
[src-accountstatus]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/users.js#L181-L240
[src-appactions]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/apps/application.jsx#L23-L54
[src-appmanifest]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/apps/manifest.json
[src-appstream]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/apps/watch-appstream.py#L252-L407
[src-appwatch]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/apps/watch-appstream.py#L18-L91
[src-autodnf4]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/packagekit/autoupdates.jsx#L80-L203
[src-autodnf5]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/packagekit/autoupdates.jsx#L206-L352
[src-autoschedule]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/packagekit/autoupdates.jsx#L354-L442
[src-avc]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/selinux/setroubleshoot-client.js
[src-bond]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/bond.jsx#L27-L109
[src-br]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/bridge.jsx#L30-L58
[src-bridge]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/bridge.py#L111-L169
[src-bridgegpl]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/channels/pcp.py#L1-L10
[src-brport]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/bridgeport.jsx#L25-L41
[src-cert]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/session/client-certificate.c
[src-cgroup]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/samples.py#L249-L355
[src-crypto]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/cryptoPolicies.jsx#L26-L104
[src-dbus]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/channels/dbus.py#L59-L100
[src-dnf5]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/_internal/dnf5daemon.ts#L639-L835
[src-expire]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/expiration-dialogs.js#L102-L112
[src-fix]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/selinux/selinux.js#L68-L110
[src-fw]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/firewall-client.js#L79-L179
[src-fwmodel]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/firewall-client.js#L196-L319
[src-fwops]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/firewall-client.js#L373-L579
[src-fwui]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/firewall.jsx
[src-groupcreate]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/group-create-dialog.js#L105-L114
[src-groupdelete]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/delete-group-dialog.js
[src-grouprename]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/rename-group-dialog.jsx#L74-L81
[src-gss]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/session/session.c#L548-L677
[src-history]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/metrics/metrics.jsx#L1635-L1799
[src-hostkeys]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/ssh-list-host-keys.sh#L33-L59
[src-hostname]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/configurationCard.jsx#L194-L257
[src-hw]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/hw-detect.js#L10-L158
[src-identity]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/systemInformationCard.jsx#L30-L86
[src-insights]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/insights.jsx#L17-L65
[src-internalmetrics]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/channels/metrics.py#L44-L170
[src-ip]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/ip-settings.jsx#L26-L115
[src-journal]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/journal.js#L14-L196
[src-journalfilters]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/logs.jsx#L43-L118
[src-journalpage]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/logsJournal.jsx#L23-L235
[src-kdump]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/kdump/kdump-client.js#L30-L148
[src-kdumpconfig]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/kdump/config-client.js#L128-L290
[src-kdumpexport]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/kdump/kdump-view.jsx#L43-L100
[src-kdumpmanifest]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/kdump/manifest.json
[src-kdumpmem]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/kdump/kdump.js#L68-L94
[src-kdumpsuse]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/kdump/config-client-suse.js#L109-L217
[src-kdumptest]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/kdump/crashkernel.sh#L1-L10
[src-kdumpui]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/kdump/kdump-view.jsx#L121-L310
[src-kdumpwrite]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/kdump/testwritable.sh#L1-L6
[src-keys]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/authorized-keys.js#L12-L156
[src-kpatch]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/packagekit/kpatch.tsx#L98-L234
[src-last]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/account-logs-panel.jsx#L17-L43
[src-license]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/README.md#L65-L73
[src-logdetail]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/logDetails.jsx#L23-L88
[src-loghelper]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/logsHelpers.js
[src-loginsummary]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/lastLogin.tsx#L42-L111
[src-mac]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/mac.jsx#L16-L44
[src-machine]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/machine-info.js
[src-manifest]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/manifest.json
[src-membership]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/account-details.js#L392-L420
[src-metriclive]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/metrics/metrics.jsx#L278-L337
[src-metrics]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/metrics/metrics.jsx#L97-L195
[src-motd]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/motdCard.jsx#L27-L92
[src-mtu]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/mtu.jsx#L19-L40
[src-nativehostnamed]: https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.hostname1.html
[src-nativejournal]: https://www.freedesktop.org/software/systemd/man/latest/sd_journal_get_fd.html
[src-nativenm]: https://networkmanager.dev/docs/api/latest/gdbus-org.freedesktop.NetworkManager.html
[src-nativepcp]: https://pcp.readthedocs.io/en/latest/
[src-nativeselinux]: https://www.man7.org/linux/man-pages/man3/security_setenforce.3.html
[src-nativesystemd]: https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.systemd1.html
[src-networkmetrics]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/samples.py#L357-L375
[src-nm]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/interfaces.js#L138-L195
[src-nmops]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/interfaces.js#L1034-L1291
[src-nmrollback]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/interfaces.js#L1751-L1938
[src-nmsettings]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/interfaces.js#L493-L821
[src-nmview]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/network-interface.jsx
[src-oscheck]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/client.js#L480-L524
[src-oscleanup]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/deploymentModals.jsx#L24-L51
[src-osclient]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/client.js#L305-L459
[src-osdeploy]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/ostree.jsx#L253-L290
[src-oslicense]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/cockpit-ostree.spec.in#L1-L8
[src-osmanifest]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/manifest.json
[src-ospin]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/ostree.jsx#L521-L561
[src-osremotes]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/remotes.js#L14-L108
[src-osreset]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/deploymentModals.jsx#L120-L141
[src-ossigs]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/client.js#L381-L416
[src-ostrans]: https://github.com/cockpit-project/cockpit-ostree/blob/dcd337b3804883614b4538c5c2bf6477c7e66646/src/client.js#L540-L624
[src-pamssh]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/pam-ssh-add/pam-ssh-add.c
[src-passexpire]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/expiration-dialogs.js#L202-L206
[src-passreset]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/password-dialogs.js#L260-L269
[src-password]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/password-dialogs.js#L19-L111
[src-pcp]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/channels/pcp.py#L124-L268
[src-pcpcompat]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/channels/pcp.py#L615-L689
[src-pcpconfig]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/metrics/metrics.jsx#L1332-L1423
[src-pkcontract]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/_internal/packagemanager-abstract.ts#L6-L139
[src-pkdetail]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/_internal/packagekit.ts#L301-L352
[src-pkhistory]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/_internal/packagekit.ts#L756-L832
[src-pkinstall]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/_internal/packagekit.ts#L500-L576
[src-pkmanager]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/packagemanager.ts#L20-L104
[src-pkmanifest]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/packagekit/manifest.json
[src-pkplacement]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/tools/cockpit.spec#L230-L262
[src-pkplan]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/_internal/packagekit.ts#L385-L498
[src-pktransaction]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/_internal/packagekit.ts#L92-L292
[src-pkupdates]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/_internal/packagekit.ts#L578-L750
[src-polkit]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/polkit.py
[src-protocol]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/doc/protocol.md#L75-L173
[src-realm]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/realmd.jsx#L95-L219
[src-remote]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/remote.py#L21-L169
[src-restarts]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/packagekit/restartservices-dialog.tsx#L55-L78
[src-rootpolicy]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/systemd/org.cockpit-project.cockpit-bridge.policy.in
[src-samples]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/samples.py#L69-L118
[src-scope]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/services.jsx#L39-L48
[src-selinux]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/selinux/selinux-client.js#L8-L115
[src-selinuxexport]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/selinux/selinux-client.js#L142-L221
[src-selinuxmanifest]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/selinux/manifest.json
[src-sensors]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/samples.py#L121-L196
[src-servicedetail]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/service.jsx#L25-L114
[src-session]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/session/session.c#L265-L442
[src-sessionend]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/logout-account-dialog.js#L18-L25
[src-shell]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/shell-dialog.js#L62-L69
[src-shutdown]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/cockpit-components-shutdown.jsx#L83-L151
[src-shutdownstate]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/shutdownStatus.tsx#L18-L50
[src-smt]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/hwinfo.jsx#L116-L179
[src-sos]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/sosreport/sosreport.jsx#L54-L187
[src-sosmanifest]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/sosreport/manifest.json
[src-sosops]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/sosreport/sosreport.jsx#L190-L287
[src-sospackaging]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/tools/cockpit.spec#L519-L585
[src-spikes]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/metrics/metrics.jsx#L1184-L1233
[src-split]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/tools/cockpit.spec#L124-L147
[src-super]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/src/cockpit/superuser.py#L185-L323
[src-team]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/team.jsx#L24-L112
[src-teamport]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/teamport.jsx#L24-L45
[src-terminal]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/terminal.jsx#L29-L46
[src-time]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/lib/serverTime.js#L114-L406
[src-timeredit]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/service-details.jsx#L381-L469
[src-timerwrite]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/timer-dialog-helpers.js#L146-L213
[src-tuned]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/tuned-dialog.jsx#L27-L257
[src-types]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/service-tabs.tsx#L16-L25
[src-unclean]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/overview-cards/uncleanShutdownStatus.jsx
[src-unitactions]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/service-details.jsx#L113-L195
[src-unitlist]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/services.jsx#L407-L510
[src-unitmethods]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/service-details.jsx#L295-L379
[src-unitrelations]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/service-details.jsx#L627-L776
[src-units]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/services.jsx#L99-L161
[src-unitwatch]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/systemd/services.jsx#L267-L381
[src-updates]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/packagekit/updates.jsx#L1154-L1458
[src-updateui]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/packagekit/updates.jsx#L730-L916
[src-usercreate]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/account-create-dialog.js#L386-L428
[src-userdelete]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/delete-account-dialog.js
[src-userdetail]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/users/account-details.js#L119-L202
[src-vlan]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/vlan.jsx
[src-wg]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/wireguard.jsx#L63-L213
[src-wifi]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/network-interface.jsx#L81-L164
[src-wifilist]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/interfaces.js#L1310-L1341
[src-wifiops]: https://github.com/cockpit-project/cockpit/blob/81517745c50d4be3e30403c9bcc2f6ce9d226b14/pkg/networkmanager/network-interface.jsx#L786-L1035
