# Webmin system, hardware, networking and cluster feature catalogue

## Findings and boundary

Webmin provides a substantially wider administration surface than the supplied Broker baseline. Its best reusable ideas are resource relationships, separate persistent/runtime state, native-manager context, per-target results and explicit operational controls. Its unrestricted root shell, remote Perl evaluation and arbitrary before/after hooks are **not** recommended Broker primitives.

This catalogue accounts for **79 of 79 current manifests** in the assigned categories: **27 System, 14 Hardware, 29 Networking and 9 Cluster**. All have meaningful state and action coverage below. It also covers **5 associated contexts**: SSH, target registry, Webmin action audit, configuration backup and health monitoring. The matching JSONL contains **274 feature records**: **261 reference capability records** plus **13 explicitly marked design proposals**. Reference records enumerate **595 granular view/observe/configure/mutate operations**. Records group one module surface, such as inventory or persistent configuration, rather than equating an entire module with one opaque “manage” action.

Eight category-boundary modules remain in the checklist with real state/control evidence: Bacula, three iSCSI target backends, printing, NIS, PPTP server and stunnel. Deeper daemon/application schemas belong to [Webmin server applications](webmin-server-applications.md). That companion catalogue owns Servers/Tools/Webmin product detail. This document owns OS administration, the 79-module category manifest and cross-domain relations. Overlap is intentional and marked; it is not an omission.

All implementation recommendations below are **proposals**, not current API claims. The supplied baseline has native host/process/network/identity/service/read-only-filesystem collectors, Linux systemd typed actions, read-only Darwin launchd, direct installed Homebrew metadata and offline Linux dpkg metadata. It has no general package writes/catalogs/repositories, filesystem edits/watches, vulnerability scan or arbitrary remote-command API. This research did not re-audit that baseline or broaden local/remote authority defaults.

## Evidence, revisions and licenses

| Source | Pinned evidence |
| --- | --- |
| Webmin source | [42d340c8210d7db97d44f7d31b607758cead2552](https://github.com/webmin/webmin/commit/42d340c8210d7db97d44f7d31b607758cead2552); source commit dated **2026-11-14T23:35:21+01:00**; inspected version file reports **2.671**. |
| Webmin documentation | [35be3ede414bac92fb5419de2ec41629c290e722](https://github.com/webmin/webmin.com/commit/35be3ede414bac92fb5419de2ec41629c290e722); source commit dated **2026-10-18T10:50:53-07:00**. Published article links are paired with pinned Markdown sources. |
| Source license | [BSD 3-Clause root license](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/LICENCE). This is not a blanket claim about every bundled third-party component. |
| Documentation license | [MIT](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/LICENSE). |
| Inspection method | Public repositories cloned read-only under <code>.research/WebminSystemResearch/</code>; manifests, module libraries, action entrypoints and official/bundled help inspected. No Webmin, installer or module script ran. No user package/filesystem inventory was collected or uploaded. |

Observed docs versions for native references include systemd 262 and UDisks 2.11.0. These are documentation versions, **not detected host versions or universal minimums**. Native feature/version checks remain required. No benchmark was run and no timing below is represented as measured performance.

Published module documentation is incomplete: among the 79 category modules, **60** have a mapped dedicated/shared published article, **10** use bundled help, **8** have only the official module manifest description in the inspected module-documentation set, and **1** uses a clearly labeled related article. Missing articles never mean missing code capability. Every module has pinned manifest and action/library citations. Newer 2026 docs for systemd, nftables and GRUB 2 are used instead of treating old 2023 pages as complete current inventories.

No source, assets or frontend implementation is imported. In particular, [libnftnl is GPLv2+](https://netfilter.org/projects/libnftnl/). Do not link/import it or any GPL/AGPL component into an MIT-only design without an approved licensing decision. Treat libnftables as unapproved until its exact library license and deployment boundary are checked. Documented IPC or independently implemented kernel UAPI is a different design choice and still needs file-level license review.

## Complete current category manifest

The following is the actual pinned <code>*/module.info</code> inventory, not a module list copied from marketing. The OS column preserves the manifest predicate verbatim. Predicates contain old OS names and some command/file expressions; they are **advertisement/selection logic, not proof of support on every modern release**. Missing OS predicates still require module installation/provider checks. Dependencies below are module dependencies, not a complete package dependency graph.

### system — 27 manifests

| Module | Current name | OS predicate | Declared dependencies | Coverage |
| --- | --- | --- | --- | --- |
| [at](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/at/module.info) | Scheduled Commands | solaris slackware-linux redhat-linux mandrake-linux debian-linux suse-linux united-linux open-linux turbo-linux corel-linux msc-linux freebsd netbsd openbsd generic-linux alpine-linux openserver macos gentoo-linux irix sol-linux coherent-linux openmamba-linux syno-linux | proc | [State/actions covered](#module-at) |
| [bacula-backup](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/module.info) | Bacula Backup System | (none declared) | proc cron 1.250 | [Boundary; state/actions covered](#module-bacula-backup) |
| [cron](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cron/module.info) | Scheduled Cron Jobs | solaris *-linux hpux freebsd osf1 irix unixware openserver macos openbsd aix netbsd windows  | proc | [State/actions covered](#module-cron) |
| [fsdump](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fsdump/module.info) | Filesystem Backup | redhat-linux mandrake-linux slackware-linux debian-linux suse-linux united-linux open-linux turbo-linux corel-linux cobalt-linux msc-linux generic-linux alpine-linux solaris freebsd macos gentoo-linux irix trustix-linux coherent-linux pardus-linux | mount cron proc mailboxes | [State/actions covered](#module-fsdump) |
| [init](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/init/module.info) | Bootup and Shutdown | solaris *-linux hpux freebsd unixware openserver openbsd osf1 irix aix macos netbsd windows  | proc inittab | [State/actions covered](#module-init) |
| [inittab](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inittab/module.info) | Initial System Bootup | solaris *-linux{-r "/etc/inittab"} hpux unixware openserver aix irix | (none declared) | [State/actions covered](#module-inittab) |
| [ldap-client](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/module.info) | LDAP Client | *-linux | (none declared) | [State/actions covered](#module-ldap-client) |
| [ldap-useradmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-useradmin/module.info) | LDAP Users and Groups | !windows | useradmin ldap-client | [State/actions covered](#module-ldap-useradmin) |
| [logrotate](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logrotate/module.info) | Log File Rotation | !windows | cron | [State/actions covered](#module-logrotate) |
| [logviewer](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logviewer/module.info) | System Logs | *-linux | proc | [State/actions covered](#module-logviewer) |
| [mailcap](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailcap/module.info) | MIME Type Programs | !windows | (none declared) | [State/actions covered](#module-mailcap) |
| [man](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/man/module.info) | System Documentation | solaris *-linux solaris freebsd openbsd irix aix hpux macos netbsd osf1 openserver | (none declared) | [State/actions covered](#module-man) |
| [mount](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mount/module.info) | Disk and Network Filesystems | *-linux solaris freebsd hpux openbsd netbsd  | proc | [State/actions covered](#module-mount) |
| [package-updates](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/package-updates/module.info) | Software Package Updates | redhat-linux debian-linux mandrake-linux/10.2-* solaris freebsd macos syno-linux alpine-linux | software cron mailboxes | [State/actions covered](#module-package-updates) |
| [pam](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pam/module.info) | PAM Authentication | *-linux slackware-linux{-d "/etc/pam.d"} macos  | (none declared) | [State/actions covered](#module-pam) |
| [passwd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/passwd/module.info) | Change Passwords | !windows | useradmin | [State/actions covered](#module-passwd) |
| [proc](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/module.info) | Running Processes | solaris *-linux hpux freebsd osf1 irix unixware openserver macos aix netbsd openbsd windows | mount | [State/actions covered](#module-proc) |
| [quota](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/module.info) | Disk Quotas | solaris *-linux hpux freebsd unixware openbsd irix netbsd macos  | mount | [State/actions covered](#module-quota) |
| [rbac](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/module.info) | RBAC and Projects | solaris/10 solaris{-r "/etc/user_attr"} | (none declared) | [State/actions covered](#module-rbac) |
| [smf](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smf/module.info) | Service Management Facility Configuration | solaris/10-* | (none declared) | [State/actions covered](#module-smf) |
| [software](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/module.info) | Software Packages | solaris coherent-linux redhat-linux mandrake-linux suse-linux united-linux hpux open-linux openserver unixware freebsd/3.0-* slackware-linux/4.0-* debian-linux/2.0-* turbo-linux openbsd corel-linux cobalt-linux netbsd msc-linux aix gentoo-linux alpine-linux trustix-linux openmamba-linux cygwin windows syno-linux | (none declared) | [State/actions covered](#module-software) |
| [syslog](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog/module.info) | System Logs RS | solaris *-linux freebsd openbsd macos hpux irix unixware aix netbsd openserver | proc | [State/actions covered](#module-syslog) |
| [syslog-ng](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog-ng/module.info) | System Logs NG | (none declared) | proc | [State/actions covered](#module-syslog-ng) |
| [system-status](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/system-status/module.info) | System Status | (none declared) | proc cron | [State/actions covered](#module-system-status) |
| [systemd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/module.info) | Systemd Services and Units | *-linux | (none declared) | [State/actions covered](#module-systemd) |
| [useradmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/module.info) | Users and Groups | slackware-linux redhat-linux mandrake-linux solaris debian-linux suse-linux united-linux hpux freebsd osf1 open-linux unixware turbo-linux openbsd corel-linux cobalt-linux irix aix netbsd msc-linux openserver generic-linux alpine-linux macos gentoo-linux trustix-linux sol-linux coherent-linux openmamba-linux pardus-linux syno-linux | (none declared) | [State/actions covered](#module-useradmin) |
| [zones](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/module.info) | Solaris Zones | solaris/10-* | net mount time useradmin | [State/actions covered](#module-zones) |

### hardware — 14 manifests

| Module | Current name | OS predicate | Declared dependencies | Coverage |
| --- | --- | --- | --- | --- |
| [bsdfdisk](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/module.info) | Partitions on Local Disks | freebsd | mount fdisk | [State/actions covered](#module-bsdfdisk) |
| [fdisk](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/module.info) | Partitions on Local Disks | *-linux | mount proc | [State/actions covered](#module-fdisk) |
| [format](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/format/module.info) | Partitions on Local Disks | solaris | mount proc | [State/actions covered](#module-format) |
| [grub2](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/module.info) | GRUB 2 Boot Loader | *-linux | (none declared) | [State/actions covered](#module-grub2) |
| [hardware-info](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hardware-info/module.info) | Hardware Information | *-linux | (none declared) | [State/actions covered](#module-hardware-info) |
| [iscsi-client](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-client/module.info) | iSCSI Client | *-linux | fdisk mount lvm | [State/actions covered](#module-iscsi-client) |
| [iscsi-server](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/module.info) | iSCSI Server | *-linux freebsd | fdisk lvm raid init | [Boundary; state/actions covered](#module-iscsi-server) |
| [iscsi-target](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/module.info) | iSCSI Target | *-linux | fdisk lvm raid init | [Boundary; state/actions covered](#module-iscsi-target) |
| [iscsi-tgtd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/module.info) | iSCSI TGTd | *-linux | fdisk lvm raid init | [Boundary; state/actions covered](#module-iscsi-tgtd) |
| [lpadmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/module.info) | Printer Administration | solaris coherent-linux redhat-linux mandrake-linux slackware-linux suse-linux united-linux debian-linux freebsd hpux unixware macos open-linux turbo-linux openbsd corel-linux irix netbsd msc-linux generic-linux alpine-linux gentoo-linux trustix-linux openmamba-linux aix pardus-linux | (none declared) | [Boundary; state/actions covered](#module-lpadmin) |
| [lvm](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lvm/module.info) | Logical Volume Management | *-linux | mount fdisk | [State/actions covered](#module-lvm) |
| [raid](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/raid/module.info) | Linux RAID | *-linux | fdisk mount | [State/actions covered](#module-raid) |
| [smart-status](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smart-status/module.info) | SMART Drive Status | *-linux freebsd macos | (none declared) | [State/actions covered](#module-smart-status) |
| [time](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/time/module.info) | System Time | *-linux solaris hpux macos freebsd netbsd openserver irix | cron | [State/actions covered](#module-time) |

### net — 29 manifests

| Module | Current name | OS predicate | Declared dependencies | Coverage |
| --- | --- | --- | --- | --- |
| [adsl-client](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/adsl-client/module.info) | ADSL Client | *-linux | net | [State/actions covered](#module-adsl-client) |
| [bandwidth](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bandwidth/module.info) | Bandwidth Monitoring | !windows | net cron | [State/actions covered](#module-bandwidth) |
| [bsdexports](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdexports/module.info) | NFS Exports | freebsd openbsd macos netbsd openserver | (none declared) | [State/actions covered](#module-bsdexports) |
| [dfsadmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dfsadmin/module.info) | NFS Shares | solaris unixware | (none declared) | [State/actions covered](#module-dfsadmin) |
| [exports](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/exports/module.info) | NFS Exports | *-linux aix  | mount 1.276 | [State/actions covered](#module-exports) |
| [fail2ban](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/module.info) | Fail2Ban Intrusion Detector | (none declared) | init | [State/actions covered](#module-fail2ban) |
| [firewall](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/module.info) | Linux Firewall (iptables) | *-linux | (none declared) | [State/actions covered](#module-firewall) |
| [firewall6](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall6/module.info) | Linux Firewall (ip6tables) | *-linux | (none declared) | [State/actions covered](#module-firewall6) |
| [firewalld](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/module.info) | FirewallD | *-linux | net init | [State/actions covered](#module-firewalld) |
| [hpuxexports](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hpuxexports/module.info) | NFS Exports | hpux | (none declared) | [State/actions covered](#module-hpuxexports) |
| [idmapd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/idmapd/module.info) | idmapd daemon | *-linux | (none declared) | [State/actions covered](#module-idmapd) |
| [inetd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inetd/module.info) | Network Services and Protocols | solaris *-linux hpux freebsd unixware openserver osf1 macos openbsd netbsd irix | (none declared) | [State/actions covered](#module-inetd) |
| [ipfilter](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfilter/module.info) | IPFilter Firewall | solaris {&has_command("ipf")} | net | [State/actions covered](#module-ipfilter) |
| [ipfw](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfw/module.info) | BSD Firewall | freebsd macos | net init | [State/actions covered](#module-ipfw) |
| [ipsec](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/module.info) | IPsec VPN Configuration | *-linux | net syslog proc | [State/actions covered](#module-ipsec) |
| [krb5](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/krb5/module.info) | Kerberos5 | *-linux | (none declared) | [State/actions covered](#module-krb5) |
| [net](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/module.info) | Network Configuration | solaris coherent-linux redhat-linux/5.0-* mandrake-linux united-linux suse-linux/6.0-* open-linux unixware turbo-linux/4.0 freebsd/3.2-* openbsd debian-linux/2.2-* cobalt-linux/2.2-* msc-linux gentoo-linux alpine-linux macos/1.5-* trustix-linux slackware-linux/8.0-* openmamba-linux cygwin windows pardus-linux | (none declared) | [State/actions covered](#module-net) |
| [nftables](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/module.info) | Linux Firewall | *-linux | (none declared) | [State/actions covered](#module-nftables) |
| [nis](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/module.info) | NIS Client and Server | redhat-linux mandrake-linux open-linux debian-linux suse-linux united-linux solaris msc-linux trustix-linux coherent-linux openmamba-linux aix | inetd useradmin | [Boundary; state/actions covered](#module-nis) |
| [pap](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pap/module.info) | PPP Dialin Server | redhat-linux mandrake-linux suse-linux united-linux slackware-linux debian-linux open-linux turbo-linux corel-linux msc-linux generic-linux alpine-linux gentoo-linux cobalt-linux solaris trustix-linux coherent-linux openmamba-linux pardus-linux | inittab | [State/actions covered](#module-pap) |
| [ppp-client](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ppp-client/module.info) | PPP Dialup Client | *-linux | proc init cron | [State/actions covered](#module-ppp-client) |
| [pptp-client](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-client/module.info) | PPTP VPN Client | *-linux | net proc syslog | [State/actions covered](#module-pptp-client) |
| [pptp-server](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/module.info) | PPTP VPN Server | *-linux freebsd | proc net pptp-client | [Boundary; state/actions covered](#module-pptp-server) |
| [sgiexports](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sgiexports/module.info) | NFS Exports | irix | (none declared) | [State/actions covered](#module-sgiexports) |
| [shorewall](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall/module.info) | Shorewall Firewall | *-linux | syslog 1.890 | [State/actions covered](#module-shorewall) |
| [shorewall6](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall6/module.info) | Shorewall6 Firewall | *-linux | syslog | [State/actions covered](#module-shorewall6) |
| [stunnel](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/module.info) | SSL Tunnels | !windows | (none declared) | [Boundary; state/actions covered](#module-stunnel) |
| [tcpwrappers](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tcpwrappers/module.info) | TCP Wrappers | (none declared) | (none declared) | [State/actions covered](#module-tcpwrappers) |
| [xinetd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xinetd/module.info) | Network Services | (none declared) | (none declared) | [State/actions covered](#module-xinetd) |

### cluster — 9 manifests

| Module | Current name | OS predicate | Declared dependencies | Coverage |
| --- | --- | --- | --- | --- |
| [cluster-copy](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-copy/module.info) | Cluster Copy Files | (none declared) | cron | [State/actions covered](#module-cluster-copy) |
| [cluster-cron](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-cron/module.info) | Cluster Cron Jobs | solaris *-linux hpux freebsd osf1 irix unixware openserver macos openbsd aix netbsd  | cron | [State/actions covered](#module-cluster-cron) |
| [cluster-passwd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-passwd/module.info) | Cluster Change Passwords | !windows | cluster-useradmin passwd useradmin | [State/actions covered](#module-cluster-passwd) |
| [cluster-shell](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-shell/module.info) | Cluster Shell Commands | (none declared) | (none declared) | [State/actions covered](#module-cluster-shell) |
| [cluster-software](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/module.info) | Cluster Software Packages | cobalt-linux mandrake-linux redhat-linux open-linux msc-linux suse-linux united-linux turbo-linux debian-linux solaris openserver gentoo-linux alpine-linux trustix-linux coherent-linux slackware-linux windows pardus-linux | software servers | [State/actions covered](#module-cluster-software) |
| [cluster-useradmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/module.info) | Cluster Users and Groups | *-linux solaris hpux freebsd osf1 unixware openbsd irix netbsd aix openserver macos  | useradmin servers | [State/actions covered](#module-cluster-useradmin) |
| [cluster-usermin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-usermin/module.info) | Cluster Usermin Servers | !windows | usermin servers | [State/actions covered](#module-cluster-usermin) |
| [cluster-webmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/module.info) | Cluster Webmin Servers | (none declared) | webmin servers | [State/actions covered](#module-cluster-webmin) |
| [heartbeat](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/module.info) | Heartbeat Monitor | *-linux freebsd | init | [State/actions covered](#module-heartbeat) |

### Associated context manifests — 5, outside the 79 count

| Module | Manifest category | Why included | Main partition |
| --- | --- | --- | --- |
| [sshd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/module.info) | Servers | Explicit SSH/security request; account/listener/service relation and safe apply. | Companion owns deeper daemon settings. |
| [servers](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/module.info) | Webmin | Target identity, grouping and RPC prerequisites for all cluster modules. | Companion owns product registry detail. |
| [webminlog](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/module.info) | Webmin | Actor/action/file-diff evidence and precise rollback boundary. | Companion owns Webmin auditing controls. |
| [backup-config](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/module.info) | Webmin | Module-declared config manifests, backup/restore/apply relation. | Companion owns product backup configuration. |
| [status](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/module.info) | No category field; Tools context | Host/service outage evidence, probe execution context and remediation policy. | Companion owns complete monitor product detail. |

### Explicit exclusions and documentation-only names

The pinned repository contains **127 top-level module manifests**. The 79 category modules plus 5 contexts above leave **43 outside this document's detailed ownership**. They are listed below, not silently collapsed. Their deeper coverage belongs to the companion catalogue; no absence claim about their capabilities is made.

| Outside ownership | Manifest IDs |
| --- | --- |
| servers (26) | [apache](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/module.info), [bind8](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/module.info), [dhcpd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/module.info), [dovecot](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/module.info), [exim](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/exim/module.info), [fetchmail](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/module.info), [htpasswd-file](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htpasswd-file/module.info), [kea-dhcp](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/module.info), [ldap-server](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/module.info), [mailboxes](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/module.info), [minecraft](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/module.info), [mysql](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/module.info), [nginx](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/module.info), [openslp](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/openslp/module.info), [postfix](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/module.info), [postgresql](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/module.info), [procmail](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/procmail/module.info), [proftpd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/module.info), [qmailadmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/module.info), [samba](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/module.info), [sarg](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sarg/module.info), [sendmail](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/module.info), [spam](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/module.info), [sqlite](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/module.info), [squid](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/module.info), [webalizer](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webalizer/module.info) |
| webmin (6) | [acl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/module.info), [change-user](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/change-user/module.info), [help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/help/module.info), [usermin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/module.info), [webmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/module.info), [webmincron](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmincron/module.info) |
| mail (1) | [filter](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filter/module.info) |
| none (10) | [cpan](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/module.info), [custom](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/module.info), [filemin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/module.info), [htaccess-htpasswd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htaccess-htpasswd/module.info), [phpini](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/module.info), [shell](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shell/module.info), [tunnel](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tunnel/module.info), [ui-demo](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ui-demo/module.info), [updown](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/updown/module.info), [xterm](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xterm/module.info) |

Documentation still contains [GRUB Legacy](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/grub-boot-loader.md), but no <code>grub</code> manifest exists in the current pinned inventory; <code>grub2</code> is current. No standalone module named kernel/sysctl, Linux auditd, SELinux, AppArmor, WireGuard, NetworkManager Wi-Fi manager, Pacemaker or Corosync appears in this category manifest. This is a bounded **manifest observation**, not a claim that Webmin cannot invoke those tools through shell/custom modules or third-party modules. Kernel-related concrete coverage here is kernel/driver/module metadata, firmware/Secure Boot, boot arguments, I/O scheduling and firewall/network settings. Generic kernel building/loading/tuning is not invented as a native current module.

## Detailed state and action catalogue

The four surfaces stay separate: **View** reads current state; **Observe** follows or schedules evidence; **Configure** changes persistent policy; **Mutate** changes runtime state, launches work or destroys data. A view can still be privileged, expensive or secret-bearing. “No separate action” means that surface is not claimed for this module, not that an unrestricted shell could not perform it.

The feature IDs shown in each section match the JSONL exactly. Each source link is pinned. Any current-reference shell option is descriptive only; recommendations later replace it with typed, capability-scoped operations.

## System details — 27 modules

<a id="module-at"></a>

### at — Scheduled Commands

| Surface | Exact fields or actions |
| --- | --- |
| State fields | job ID; account; scheduled timestamp; created time; command/script; working directory; mail flag; allowed/denied users; atd state |
| View | List queued one-shot jobs and inspect script, account and date |
| Configure | Create one-shot scheduled command with working directory and mail flag<br>Change at.allow/at.deny access policy<br>Enable or disable at daemon boot startup |
| Mutate | Delete selected queued job<br>Start or stop at daemon |

**Reference mechanism:** at spool parser plus at/atrm and cron-style allow/deny files.

**Relations:** schedule-user; schedule-execution; schedule-service.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Only authorized owner schedules are readable/editable; root needed for another user or system schedules.

**Evidence:** [official article](https://webmin.com/docs/modules/scheduled-commands/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/scheduled-commands.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/at/module.info); [at/at-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/at/at-lib.pl); [at/linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/at/linux-lib.pl); [at/create_job.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/at/create_job.cgi); [at/delete_job.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/at/delete_job.cgi); [at/save_allow.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/at/save_allow.cgi).

**JSONL IDs:** <code>WM.SYS.AT.VIEW</code>, <code>WM.SYS.AT.CONFIGURE</code>, <code>WM.SYS.AT.MUTATE</code>.

<a id="module-bacula-backup"></a>

### bacula-backup — Bacula Backup System

| Surface | Exact fields or actions |
| --- | --- |
| State fields | director/client/storage; file set; schedule; pool/volume; backup job/history/status; device/extent; group job; catalog backend; running JobId |
| View | Inspect backup topology, configured jobs, catalog history and director/client/storage status |
| Observe | Read running backup job status and output |
| Configure | Create or edit backup job, fileset, client, storage, pool, schedule and group definitions<br>Label or update volume metadata |
| Mutate | Start backup or restore<br>Cancel selected running JobId<br>Mount/unmount or label media<br>Start, stop or reload Bacula components |

**Reference mechanism:** Bacula configuration parser, bconsole commands/catalog queries and service commands.

**Relations:** backup-job-client; backup-job-fileset; backup-job-pool; pool-volume; backup-job-storage; director-catalog.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** System-category boundary module. Deeper daemon/schema/catalog details belong to webmin-server-applications.md. No dedicated published Webmin module page at pinned docs revision; bundled help exists.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/help/intro.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/module.info); [bacula-backup/bacula-backup-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/bacula-backup-lib.pl); [bacula-backup/list_jobs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/list_jobs.cgi); [bacula-backup/dirstatus_form.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/dirstatus_form.cgi); [bacula-backup/backup.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/backup.cgi); [bacula-backup/restore.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/restore.cgi); [bacula-backup/cancel_jobs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/cancel_jobs.cgi).

**JSONL IDs:** <code>WM.SYS.BACULA_BACKUP.VIEW</code>, <code>WM.SYS.BACULA_BACKUP.OBSERVE</code>, <code>WM.SYS.BACULA_BACKUP.CONFIGURE</code>, <code>WM.SYS.BACULA_BACKUP.MUTATE</code>.

<a id="module-cron"></a>

### cron — Scheduled Cron Jobs

| Surface | Exact fields or actions |
| --- | --- |
| State fields | job account; cron fields/special time; active flag; command; percent-encoded stdin; environment; source file/line; run-parts child; next run; running process |
| View | List, search and inspect per-user/system cron jobs<br>Expand run-parts and compute next run<br>Inspect job environment and current execution |
| Configure | Create, edit, deactivate, delete or reorder cron job<br>Add or edit crontab environment variable<br>Edit full authorized crontab<br>Change cron.allow/cron.deny policy |
| Mutate | Run selected job immediately<br>Stop running cron job process tree<br>Start or stop cron daemon |

**Reference mechanism:** cron spool/system file parsing, crontab replacement and process execution wrappers.

**Relations:** cron-file-job; job-environment; job-account; job-process; cron-runparts.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Only authorized owner schedules are readable/editable; root needed for another user or system schedules.

**Evidence:** [official article](https://webmin.com/docs/modules/scheduled-cron-jobs/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/scheduled-cron-jobs.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cron/module.info); [cron/cron-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cron/cron-lib.pl); [cron/save_cron.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cron/save_cron.cgi); [cron/save_env.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cron/save_env.cgi); [cron/save_manual.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cron/save_manual.cgi); [cron/exec_cron.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cron/exec_cron.cgi); [cron/kill_cron.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cron/kill_cron.cgi).

**JSONL IDs:** <code>WM.SYS.CRON.VIEW</code>, <code>WM.SYS.CRON.CONFIGURE</code>, <code>WM.SYS.CRON.MUTATE</code>.

<a id="module-fsdump"></a>

### fsdump — Filesystem Backup

| Surface | Exact fields or actions |
| --- | --- |
| State fields | backup job ID; source filesystems/directories; dump/tar backend; full/incremental level; destination file/tape/SSH/FTP; schedule/follow-on job; compression/exclusions; verification setting; PID/start/end/status; before/after policy |
| View | Inspect configured backup jobs, destination, schedule and prior run status<br>Inspect running backup and restoration options |
| Observe | Run scheduled backup and optional follow-on jobs<br>Record running/complete/failed/verifyfailed state and email output |
| Configure | Create, edit or delete backup definition<br>Choose exclusions, incremental level, destination, compression and verification<br>Define before/after commands (reference only) |
| Mutate | Run backup now<br>Verify supported archive after backup<br>Restore selected files or filesystem to explicit destination<br>Cancel running backup<br>Change tape handling |

**Reference mechanism:** dump/restore, tar and platform-specific backup commands; cron wrappers, SSH/FTP and status files.

**Relations:** backup-job-source; backup-run-artifact; backup-job-schedule; backup-job-follows; restore-run-archive.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/filesystem-backup/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/filesystem-backup.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fsdump/module.info); [fsdump/fsdump-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fsdump/fsdump-lib.pl); [fsdump/linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fsdump/linux-lib.pl); [fsdump/backup.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fsdump/backup.pl); [fsdump/save_dump.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fsdump/save_dump.cgi); [fsdump/restore.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fsdump/restore.cgi); [fsdump/kill.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fsdump/kill.cgi).

**JSONL IDs:** <code>WM.SYS.FSDUMP.VIEW</code>, <code>WM.SYS.FSDUMP.OBSERVE</code>, <code>WM.SYS.FSDUMP.CONFIGURE</code>, <code>WM.SYS.FSDUMP.MUTATE</code>.

<a id="module-init"></a>

### init — Bootup and Shutdown

| Surface | Exact fields or actions |
| --- | --- |
| State fields | provider and action name; description; boot enablement/runlevels/order; live status; script/unit/plist source; start/stop command; manager-specific attributes |
| View | List startup actions and inspect provider-specific definitions<br>Distinguish systemd, SysV, Upstart, OpenRC, BSD rc, launchd, legacy hostconfig and Windows service adapters |
| Configure | Enable or disable boot action<br>Create, edit or delete startup definition<br>Change runlevel/start order or local startup commands |
| Mutate | Start, stop, restart, reload or request status<br>Reboot or shut down host after confirmation |

**Reference mechanism:** OS-selected script/unit/plist parsers and service-manager commands.

**Relations:** startup-definition-service; service-process; host-boot; service-config.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** System manager control requires root or polkit authorization; user-manager access must use the selected Unix principal.

**Evidence:** [official article](https://webmin.com/docs/modules/bootup-and-shutdown/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/bootup-and-shutdown.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/init/module.info); [init/init-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/init/init-lib.pl); [init/mass_start_stop.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/init/mass_start_stop.cgi); [init/mass_launchd.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/init/mass_launchd.cgi); [init/reboot.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/init/reboot.cgi); [init/shutdown.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/init/shutdown.cgi); [init/save_systemd.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/init/save_systemd.cgi).

**JSONL IDs:** <code>WM.SYS.INIT.VIEW</code>, <code>WM.SYS.INIT.CONFIGURE</code>, <code>WM.SYS.INIT.MUTATE</code>.

<a id="module-inittab"></a>

### inittab — Initial System Bootup

| Surface | Exact fields or actions |
| --- | --- |
| State fields | entry ID; runlevels; action; process command; active/comment state; source line range |
| View | Inspect initial-runlevel and low-level boot entries |
| Configure | Create, edit, deactivate or delete inittab entry<br>Choose initdefault/runlevels/action/process |
| Mutate | Request telinit q to reread configuration |

**Reference mechanism:** undefined.

**Relations:** boot-entry-process; boot-entry-runlevel.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inittab/help/index.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inittab/module.info); [inittab/inittab-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inittab/inittab-lib.pl); [inittab/save_inittab.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inittab/save_inittab.cgi); [inittab/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inittab/apply.cgi).

**JSONL IDs:** <code>WM.SYS.INITTAB.VIEW</code>, <code>WM.SYS.INITTAB.CONFIGURE</code>, <code>WM.SYS.INITTAB.MUTATE</code>.

<a id="module-ldap-client"></a>

### ldap-client — LDAP Client

| Surface | Exact fields or actions |
| --- | --- |
| State fields | server URI/host; protocol/TLS/bind settings; search base per database; NSS source order/action; PAM integration; naming-service daemon state; browsed DN/attributes |
| View | Inspect LDAP identity client configuration and search bases<br>Browse authorized directory entries<br>Check server connectivity and client setup |
| Configure | Set LDAP servers, bind/TLS and search bases<br>Configure passwd/group and other NSS source order<br>Configure related PAM integration |
| Mutate | Start, stop or restart relevant client caching daemon<br>Apply client integration fixup |

**Reference mechanism:** LDAP client config/NSS/PAM file edits, Net::LDAP-style protocol access and daemon commands.

**Relations:** identity-client-directory; NSS-database-source; PAM-service-provider; directory-entry-DN.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Public identity fields may be readable unprivileged. Account mutation, password changes and protected attributes require dedicated privilege.

**Evidence:** [official article](https://webmin.com/docs/modules/ldap-client/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ldap-client.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/module.info); [ldap-client/ldap-client-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/ldap-client-lib.pl); [ldap-client/switch-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/switch-lib.pl); [ldap-client/save_server.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/save_server.cgi); [ldap-client/save_base.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/save_base.cgi); [ldap-client/save_switch.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/save_switch.cgi); [ldap-client/save_pam.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/save_pam.cgi); [ldap-client/check.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/check.cgi); [ldap-client/browser.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-client/browser.cgi).

**JSONL IDs:** <code>WM.SYS.LDAP_CLIENT.VIEW</code>, <code>WM.SYS.LDAP_CLIENT.CONFIGURE</code>, <code>WM.SYS.LDAP_CLIENT.MUTATE</code>.

<a id="module-ldap-useradmin"></a>

### ldap-useradmin — LDAP Users and Groups

| Surface | Exact fields or actions |
| --- | --- |
| State fields | DN; uid/uidNumber/gidNumber; home/shell; object classes; group members; password-aging/lock policy; configured extra attributes; optional Samba/Cyrus integration state |
| View | List and search LDAP users and groups<br>Inspect schema-backed attributes and raw entry representation |
| Configure | Create, edit or delete directory user/group<br>Change memberships and supported account attributes<br>Batch import account actions<br>Set configured schema-specific fields |
| Mutate | Create home or update Samba/IMAP/quota integration where configured (reference application hooks) |

**Reference mechanism:** LDAP add/modify/delete with schema-specific account and optional application hooks.

**Relations:** LDAP-user-DN; LDAP-user-group; LDAP-object-schema; directory-account-home.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Public identity fields may be readable unprivileged. Account mutation, password changes and protected attributes require dedicated privilege.

**Evidence:** [official article](https://webmin.com/docs/modules/ldap-users-and-groups/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ldap-users-and-groups.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-useradmin/module.info); [ldap-useradmin/ldap-useradmin-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-useradmin/ldap-useradmin-lib.pl); [ldap-useradmin/save_user.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-useradmin/save_user.cgi); [ldap-useradmin/save_group.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-useradmin/save_group.cgi); [ldap-useradmin/batch_exec.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-useradmin/batch_exec.cgi).

**JSONL IDs:** <code>WM.SYS.LDAP_USERADMIN.VIEW</code>, <code>WM.SYS.LDAP_USERADMIN.CONFIGURE</code>, <code>WM.SYS.LDAP_USERADMIN.MUTATE</code>.

<a id="module-logrotate"></a>

### logrotate — Log File Rotation

| Surface | Exact fields or actions |
| --- | --- |
| State fields | log path/glob; period/size threshold; rotations retained; compression; create ownership/mode; missing/empty policy; pre/post scripts; included config origin; execution schedule |
| View | Inspect global and per-log rotation rules and source files |
| Configure | Create, edit or delete rotation stanza<br>Set age/size/count/compression/create policy<br>Set pre/post scripts (reference only)<br>Change scheduled rotation time |
| Mutate | Force rotation of selected log set now |

**Reference mechanism:** logrotate file parser/local override writes, schedule edits and logrotate -f.

**Relations:** rotation-rule-log-file; rotation-rule-schedule; rotation-rule-config.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Read only authorized logs. Changing daemon configuration, ownership or rotation policy normally requires root.

**Qualification:** Current source preserves vendor config through writable local override handling. Force rotation can run configured scripts.

**Evidence:** [official article](https://webmin.com/docs/modules/log-file-rotation/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/log-file-rotation.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logrotate/module.info); [logrotate/logrotate-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logrotate/logrotate-lib.pl); [logrotate/save_log.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logrotate/save_log.cgi); [logrotate/save_sched.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logrotate/save_sched.cgi); [logrotate/force.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logrotate/force.cgi).

**JSONL IDs:** <code>WM.SYS.LOGROTATE.VIEW</code>, <code>WM.SYS.LOGROTATE.CONFIGURE</code>, <code>WM.SYS.LOGROTATE.MUTATE</code>.

<a id="module-logviewer"></a>

### logviewer — System Logs

| Surface | Exact fields or actions |
| --- | --- |
| State fields | log source identity; source module; file or journal command; unit; priority; kernel/boot/time selector; match mode; context line count; line limit/order; compressed archive source |
| View | Discover log files from configured modules and extra logs<br>Search text or regex with optional surrounding context<br>Read files and compressed logs<br>Select journal priority, kernel, service-unit and time views |
| Observe | Follow permitted journal views with progressive output |
| Configure | Configure allowed extra log sources, limits, reverse order and context |

**Reference mechanism:** module log discovery, bounded tail/grep/decompress pipelines, journalctl views and follow pipe.

**Relations:** log-source-module; journal-unit; journal-boot; file-rotation.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Read only authorized logs. Changing daemon configuration, ownership or rotation policy normally requires root.

**Qualification:** Dedicated logviewer docs absent from pinned Modules directory; System Logs is related context, not evidence for all logviewer details. Follow CGI pipes journalctl; browser abort is not a durable typed cancel receipt.

**Evidence:** [related official article, not a dedicated module guide](https://webmin.com/docs/modules/system-logs/); [pinned related article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/system-logs.md); [official manifest description; no dedicated guide in inspected set](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logviewer/module.info); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logviewer/module.info); [logviewer/logviewer-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logviewer/logviewer-lib.pl); [logviewer/view_log.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logviewer/view_log.cgi); [logviewer/view_log_progress.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logviewer/view_log_progress.cgi).

**JSONL IDs:** <code>WM.SYS.LOGVIEWER.VIEW</code>, <code>WM.SYS.LOGVIEWER.OBSERVE</code>, <code>WM.SYS.LOGVIEWER.CONFIGURE</code>.

<a id="module-mailcap"></a>

### mailcap — MIME Type Programs

| Surface | Exact fields or actions |
| --- | --- |
| State fields | MIME type; handler command; options/test command; source line range |
| View | Inspect system MIME-to-handler mappings |
| Configure | Create, edit or delete mailcap handler mapping and options |

**Reference mechanism:** mailcap text parser and file replacement.

**Relations:** MIME-type-executable-handler.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Evidence:** [official article](https://webmin.com/docs/modules/mime-type-programs/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/mime-type-programs.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailcap/module.info); [mailcap/mailcap-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailcap/mailcap-lib.pl); [mailcap/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailcap/save.cgi); [mailcap/delete.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailcap/delete.cgi).

**JSONL IDs:** <code>WM.SYS.MAILCAP.VIEW</code>, <code>WM.SYS.MAILCAP.CONFIGURE</code>.

<a id="module-man"></a>

### man — System Documentation

| Surface | Exact fields or actions |
| --- | --- |
| State fields | document type; manual name/section; search term; package documentation path; HOWTO/kernel/Perl documentation source |
| View | Search manual pages and package documentation<br>Read installed manual, HOWTO, kernel and Perl documentation |
| Configure | Set authorized search/documentation paths and access policy |

**Reference mechanism:** installed documentation readers/search and man/formatting commands.

**Relations:** package-documentation; API-manual-section; installed-capability-doc.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Apply least privilege per source and action; agent registration never grants OS root implicitly.

**Evidence:** [official article](https://webmin.com/docs/modules/system-documentation/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/system-documentation.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/man/module.info); [man/man-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/man/man-lib.pl); [man/search.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/man/search.cgi); [man/view_man.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/man/view_man.cgi); [man/view_doc.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/man/view_doc.cgi); [man/view_howto.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/man/view_howto.cgi); [man/view_kernel.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/man/view_kernel.cgi); [man/view_perl.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/man/view_perl.cgi).

**JSONL IDs:** <code>WM.SYS.MAN.VIEW</code>, <code>WM.SYS.MAN.CONFIGURE</code>.

<a id="module-mount"></a>

### mount — Disk and Network Filesystems

| Surface | Exact fields or actions |
| --- | --- |
| State fields | device/source; mount point; filesystem type; active mount options; persistent fstab/vfstab entry; boot flag; fsck/pass order; used/free/inode counts; NFS/CIFS endpoint; swap priority/size; filesystem users |
| View | List active and boot-time mounts separately<br>Inspect capacity, inode usage and filesystem type/options<br>Locate processes using filesystem<br>Browse available NFS exports or CIFS shares when requested |
| Configure | Add, edit or remove persistent local, NFS, CIFS, bind/automounter or swap entry<br>Set mount options, boot behavior and fsck order<br>Create swap file |
| Mutate | Mount, remount or unmount selected filesystem<br>Activate or deactivate swap<br>Force unmount only when supported and explicitly confirmed |

**Reference mechanism:** fstab/vfstab and mount-state parsers; mount/umount, swap and filesystem-specific commands.

**Relations:** mount-filesystem; filesystem-block-device; mount-namespace; mount-process; remote-mount-endpoint; swap-backing.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/disk-and-network-filesystems/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/disk-and-network-filesystems.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mount/module.info); [mount/mount-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mount/mount-lib.pl); [mount/linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mount/linux-lib.pl); [mount/save_mount.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mount/save_mount.cgi); [mount/create_swap.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mount/create_swap.cgi); [mount/mount.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mount/mount.cgi); [mount/unmount.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mount/unmount.cgi).

**JSONL IDs:** <code>WM.SYS.MOUNT.VIEW</code>, <code>WM.SYS.MOUNT.CONFIGURE</code>, <code>WM.SYS.MOUNT.MUTATE</code>.

<a id="module-package-updates"></a>

### package-updates — Software Package Updates

| Surface | Exact fields or actions |
| --- | --- |
| State fields | installed/candidate version and epoch; security flag and source; held flag; update system; solver operation list; repository configuration; cache freshness/error; running update PID/packages; reboot-required indication; scheduled policy |
| View | List all, security or held updates and available packages<br>Inspect changelog and dependency transaction preview where backend supports it<br>View repository and update progress state<br>Check reboot-needed evidence |
| Observe | Schedule update checks and email reports<br>Expose active update progress marker |
| Configure | Create, delete, enable or disable supported repository<br>Hold or unhold installed package<br>Schedule checks or all/security updates<br>Optionally disable overlapping OS automatic-update services |
| Mutate | Refresh repository/catalog caches<br>Install selected updates or new packages<br>Explicitly override hold for one supported transaction<br>Request reboot separately |

**Reference mechanism:** package-manager catalog/solver/update commands, repository edits, held-package policy, cache/progress files and cron.

**Relations:** package-candidate; candidate-advisory-classification; update-transaction-package; repo-catalog; update-reboot.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Installed metadata often readable. Repository changes, installs, removals and updates require package-manager authority.

**Qualification:** Security flags are package-manager metadata, not CVE scanning. Current source supports APT/DNF/YUM holds. Background refresh can change caches and contact repositories; it is not a pure installed-inventory read.

**Evidence:** [official article](https://webmin.com/docs/modules/software-package-updates/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/software-package-updates.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/package-updates/module.info); [package-updates/package-updates-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/package-updates/package-updates-lib.pl); [package-updates/update.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/package-updates/update.cgi); [package-updates/save_sched.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/package-updates/save_sched.cgi); [package-updates/save_repos.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/package-updates/save_repos.cgi); [software/apt-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/apt-lib.pl); [software/yum-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/yum-lib.pl); [software/apk-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/apk-lib.pl).

**JSONL IDs:** <code>WM.SYS.PACKAGE_UPDATES.VIEW</code>, <code>WM.SYS.PACKAGE_UPDATES.OBSERVE</code>, <code>WM.SYS.PACKAGE_UPDATES.CONFIGURE</code>, <code>WM.SYS.PACKAGE_UPDATES.MUTATE</code>.

<a id="module-pam"></a>

### pam — PAM Authentication

| Surface | Exact fields or actions |
| --- | --- |
| State fields | service file; ordered auth/account/password/session entries; control flag; module name; arguments; include relationship; available PAM shared objects |
| View | Inspect supported PAM stack entries, includes and installed modules |
| Configure | Create or delete PAM service stack<br>Add, edit, delete or reorder supported module entry<br>Edit stack includes and module arguments |

**Reference mechanism:** PAM file/library enumeration and ordered textual edits.

**Relations:** PAM-service-stack-entry; PAM-entry-module; PAM-stack-include; login-auth-policy.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Security config often protected; write/control needs separately scoped root or service authority.

**Qualification:** Parser explicitly ignores extended bracket-control lines. Preserve unknown syntax; this is not complete effective-PAM evaluation.

**Evidence:** [official manifest description; no dedicated guide in inspected set](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pam/module.info); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pam/module.info); [pam/pam-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pam/pam-lib.pl); [pam/save_mod.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pam/save_mod.cgi); [pam/save_inc.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pam/save_inc.cgi); [pam/move.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pam/move.cgi); [pam/create_pam.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pam/create_pam.cgi).

**JSONL IDs:** <code>WM.SYS.PAM.VIEW</code>, <code>WM.SYS.PAM.CONFIGURE</code>.

<a id="module-passwd"></a>

### passwd — Change Passwords

| Surface | Exact fields or actions |
| --- | --- |
| State fields | selected account; local/LDAP password provider; change permission; force-change/aging state; rate-limit outcome |
| View | List accounts whose passwords caller may change |
| Configure | Change selected account password<br>Require password change at next login where backend supports it<br>Select authorized cross-module synchronization behavior |

**Reference mechanism:** target account-provider password encryption/modification with locks and before/after hooks.

**Relations:** account-password-policy; account-auth-provider.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Public identity fields may be readable unprivileged. Account mutation, password changes and protected attributes require dedicated privilege.

**Evidence:** [official article](https://webmin.com/docs/modules/change-passwords/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/change-passwords.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/passwd/module.info); [passwd/passwd-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/passwd/passwd-lib.pl); [passwd/save_passwd.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/passwd/save_passwd.cgi).

**JSONL IDs:** <code>WM.SYS.PASSWD.VIEW</code>, <code>WM.SYS.PASSWD.CONFIGURE</code>.

<a id="module-proc"></a>

### proc — Running Processes

| Surface | Exact fields or actions |
| --- | --- |
| State fields | PID; PPID; owner and real/effective user/group; process group; command and arguments; RSS bytes; CPU percentage and accumulated time; start time; nice; TTY; open files; socket endpoints; kernel and uptime |
| View | List and sort by PID tree, owner, memory or CPU<br>Search by owner, command, CPU threshold, file, filesystem, port or IP<br>Inspect parent/child, open-file and socket relations |
| Observe | Attach syscall trace where platform strace/truss support exists |
| Configure | Set nice level<br>Set Linux I/O scheduling class and priority |
| Mutate | Send TERM, KILL, HUP, STOP, CONT or selected signal<br>Start foreground or background command with input (reference only; not proposed Broker API) |

**Reference mechanism:** ps/renice/ionice, fuser/lsof and strace/truss; Unix signal syscalls.

**Relations:** process-parent; process-user; process-open-file; process-socket; process-mount; process-service.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reads depend on process ownership, hidepid, ptrace policy and platform; control requires ownership or specific privilege.

**Evidence:** [official article](https://webmin.com/docs/modules/running-processes/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/running-processes.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/module.info); [proc/proc-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/proc-lib.pl); [proc/linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/linux-lib.pl); [proc/open_files.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/open_files.cgi); [proc/trace.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/trace.cgi); [proc/kill_proc.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/kill_proc.cgi); [proc/renice_proc.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/renice_proc.cgi); [proc/run.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/run.cgi).

**JSONL IDs:** <code>WM.SYS.PROC.VIEW</code>, <code>WM.SYS.PROC.OBSERVE</code>, <code>WM.SYS.PROC.CONFIGURE</code>, <code>WM.SYS.PROC.MUTATE</code>.

<a id="module-quota"></a>

### quota — Disk Quotas

| Surface | Exact fields or actions |
| --- | --- |
| State fields | filesystem and quota backend; user/group ID; used blocks/inodes; soft/hard limits; grace deadlines; quota enablement; Btrfs filesystem UUID/accounting mode/consistency; qgroup ID/path; referenced/exclusive bytes and limits |
| View | Inspect per-filesystem user/group quota use, limits and grace<br>List Btrfs subvolume qgroups and accounting health |
| Observe | Schedule quota warning email checks |
| Configure | Set user/group soft/hard block and inode limits<br>Set grace periods<br>Copy quota settings to selected users/groups<br>Set default quotas for new accounts<br>Set Btrfs referenced/exclusive qgroup limits |
| Mutate | Enable, disable or check filesystem quotas<br>Enable Btrfs full/simple accounting when supported<br>Disable Btrfs quotas after destructive confirmation<br>Start full-accounting rescan |

**Reference mechanism:** quota/repquota/setquota/edquota/xfs_quota and Btrfs commands; mount/quota state files.

**Relations:** filesystem-quota-policy; quota-subject-UID/GID; Btrfs-filesystem-qgroup; subvolume-qgroup.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Btrfs qgroups do not equal per-user quotas. Top-level 0/5 is read-only in UI; filesystem-wide delegated access is required. Helper functions for higher qgroup relationships exist, but no matching public CGI claim is made here.

**Evidence:** [official article](https://webmin.com/docs/modules/disk-quotas/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/disk-quotas.md); [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/help/btrfs.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/module.info); [quota/quota-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/quota-lib.pl); [quota/linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/linux-lib.pl); [quota/save_user_quota.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/save_user_quota.cgi); [quota/save_group_quota.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/save_group_quota.cgi); [quota/btrfs_action.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/btrfs_action.cgi); [quota/save_btrfs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/save_btrfs.cgi).

**JSONL IDs:** <code>WM.SYS.QUOTA.VIEW</code>, <code>WM.SYS.QUOTA.OBSERVE</code>, <code>WM.SYS.QUOTA.CONFIGURE</code>, <code>WM.SYS.QUOTA.MUTATE</code>.

<a id="module-rbac"></a>

### rbac — RBAC and Projects

| Surface | Exact fields or actions |
| --- | --- |
| State fields | user attributes/roles; rights profiles; authorizations; execution attributes; project users/groups; resource controls; policy values; recursive role/profile links |
| View | Inspect Solaris RBAC users, roles, profiles, authorizations, execution attributes, projects and policy |
| Configure | Create, edit or delete role/user attribute, profile, authorization, execution attribute or project<br>Set policy defaults and project resource controls |

**Reference mechanism:** Solaris RBAC/project/security-policy file parsers and writes.

**Relations:** user-role; role-profile; profile-authorization; profile-execution; project-member; project-resource-control.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Security config often protected; write/control needs separately scoped root or service authority.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/help/users.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/module.info); [rbac/rbac-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/rbac-lib.pl); [rbac/save_user.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/save_user.cgi); [rbac/save_prof.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/save_prof.cgi); [rbac/save_auth.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/save_auth.cgi); [rbac/save_exec.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/save_exec.cgi); [rbac/save_project.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/save_project.cgi); [rbac/save_policy.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/rbac/save_policy.cgi).

**JSONL IDs:** <code>WM.SYS.RBAC.VIEW</code>, <code>WM.SYS.RBAC.CONFIGURE</code>.

<a id="module-smf"></a>

### smf — Service Management Facility Configuration

| Surface | Exact fields or actions |
| --- | --- |
| State fields | FMRI; state/next state; start time; instance; restarter; dependency/dependent tree; property groups and typed properties; manifest; service log path |
| View | List and search enabled/disabled Solaris service instances<br>Inspect dependency graph, logs and properties |
| Configure | Create/import service manifest with wizard<br>Add, edit or delete property groups and properties<br>Configure dependency/restart and execution properties |
| Mutate | Enable, disable, restart, refresh, clear maintenance or delete selected service instances through SMF commands |

**Reference mechanism:** undefined.

**Relations:** SMF-instance-dependency; SMF-property-group; SMF-manifest; SMF-log.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** System manager control requires root or polkit authorization; user-manager access must use the selected Unix principal.

**Qualification:** Bundled help explicitly calls itself incomplete. Solaris-specific adapter, not Linux systemd parity.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smf/help/index_detail.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smf/module.info); [smf/smf-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smf/smf-lib.pl); [smf/instance_viewer.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smf/instance_viewer.cgi); [smf/property_editor.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smf/property_editor.cgi); [smf/property_group_editor.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smf/property_group_editor.cgi); [smf/smfwizard_process_submit.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smf/smfwizard_process_submit.cgi).

**JSONL IDs:** <code>WM.SYS.SMF.VIEW</code>, <code>WM.SYS.SMF.CONFIGURE</code>, <code>WM.SYS.SMF.MUTATE</code>.

<a id="module-software"></a>

### software — Software Packages

| Surface | Exact fields or actions |
| --- | --- |
| State fields | package name/version/epoch/architecture; package system; description/class/vendor; installation metadata; dependencies; owned files and attributes; verification differences; file-to-package owner |
| View | List, search and inspect installed packages<br>Inspect package file contents/ownership and integrity check results<br>Resolve owning package for path |
| Configure | Choose native backend install/remove options |
| Mutate | Install package from local file, upload, URL or configured source<br>Remove selected package(s)<br>Run backend-specific package-file verification |

**Reference mechanism:** ecosystem-specific metadata parsers/commands and package-manager install/remove/verification commands.

**Relations:** package-dependency; package-owned-file; file-package; package-backend.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Installed metadata often readable. Repository changes, installs, removals and updates require package-manager authority.

**Qualification:** Backend families in source include RPM, dpkg/APT, APK, pkg/pkgsrc/pkgin, BSD ports, pkgadd/CSW, HP-UX, AIX, Slackware, emerge, urpmi, ipkg, Cygwin and Windows MSI; source availability does not prove every backend works on current OS releases.

**Evidence:** [official article](https://webmin.com/docs/modules/software-packages/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/software-packages.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/module.info); [software/software-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/software-lib.pl); [software/debian-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/debian-lib.pl); [software/rpm-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/rpm-lib.pl); [software/apk-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/apk-lib.pl); [software/pkgsrc-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/pkgsrc-lib.pl); [software/install_pack.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/install_pack.cgi); [software/delete_packs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/delete_packs.cgi); [software/file_info.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/software/file_info.cgi).

**JSONL IDs:** <code>WM.SYS.SOFTWARE.VIEW</code>, <code>WM.SYS.SOFTWARE.CONFIGURE</code>, <code>WM.SYS.SOFTWARE.MUTATE</code>.

<a id="module-syslog"></a>

### syslog — System Logs RS

| Surface | Exact fields or actions |
| --- | --- |
| State fields | facility selectors; priority selectors; destination kind/path/host; active rule; source line; daemon PID; discovered log files |
| View | Inspect classic syslog/rsyslog selector-destination rules and available files |
| Configure | Create, edit, deactivate or delete logging destination rule<br>Select facilities, severity and remote forwarding destination |
| Mutate | Start daemon or reload configuration through configured command/HUP |

**Reference mechanism:** syslog/rsyslog file selector parser, locked config writes and daemon command/HUP.

**Relations:** log-rule-destination; facility-severity; daemon-config; log-file.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Read only authorized logs. Changing daemon configuration, ownership or rotation policy normally requires root.

**Evidence:** [official article](https://webmin.com/docs/modules/system-logs/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/system-logs.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog/module.info); [syslog/syslog-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog/syslog-lib.pl); [syslog/save_log.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog/save_log.cgi); [syslog/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog/restart.cgi).

**JSONL IDs:** <code>WM.SYS.SYSLOG.VIEW</code>, <code>WM.SYS.SYSLOG.CONFIGURE</code>, <code>WM.SYS.SYSLOG.MUTATE</code>.

<a id="module-syslog-ng"></a>

### syslog-ng — System Logs NG

| Surface | Exact fields or actions |
| --- | --- |
| State fields | source definitions; destination definitions; filter expressions; log paths; global options; dependencies; file origin; daemon state |
| View | List sources, destinations, filters and log-path references<br>Discover output files |
| Configure | Create, edit, rename or delete source, destination, filter or log path<br>Edit global options with dependency checks |
| Mutate | Start, stop or apply daemon configuration |

**Reference mechanism:** syslog-ng config AST/reference edits and daemon apply/start/stop commands.

**Relations:** log-path-source; log-path-filter; log-path-destination.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Read only authorized logs. Changing daemon configuration, ownership or rotation policy normally requires root.

**Evidence:** [official article](https://webmin.com/docs/modules/system-logs-ng/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/system-logs-ng.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog-ng/module.info); [syslog-ng/syslog-ng-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog-ng/syslog-ng-lib.pl); [syslog-ng/save_source.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog-ng/save_source.cgi); [syslog-ng/save_destination.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog-ng/save_destination.cgi); [syslog-ng/save_filter.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog-ng/save_filter.cgi); [syslog-ng/save_log.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog-ng/save_log.cgi); [syslog-ng/save_options.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog-ng/save_options.cgi); [syslog-ng/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/syslog-ng/apply.cgi).

**JSONL IDs:** <code>WM.SYS.SYSLOG_NG.VIEW</code>, <code>WM.SYS.SYSLOG_NG.CONFIGURE</code>, <code>WM.SYS.SYSLOG_NG.MUTATE</code>.

<a id="module-system-status"></a>

### system-status — System Status

| Surface | Exact fields or actions |
| --- | --- |
| State fields | load1/load5/load15; process count; memory/swap; kernel/architecture; disk total/free/per-filesystem; possible package updates/reboot-needed; CPU/fan/drive temperatures; CPU/I/O/network history; collection timestamp |
| View | Read shared collected system information and historical series<br>Distinguish cached and freshly collected values |
| Observe | Collect periodically and at boot through Webmin scheduled functions<br>Retain bounded historical counters and maxima |
| Configure | Change collector interval, package/temp collection and interface selection |
| Mutate | Request explicit recollection |

**Reference mechanism:** Shared collector aggregation, serialized cache/history files and Webmin scheduled functions.

**Relations:** host-observation-series; host-package-update; filesystem-capacity; interface-counter.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Apply least privilege per source and action; agent registration never grants OS root implicitly.

**Qualification:** Background library module, not standalone dashboard frontend. Historical network collection includes legacy interface-name and ifconfig assumptions; do not transplant them.

**Evidence:** [official manifest description; no dedicated guide in inspected set](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/system-status/module.info); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/system-status/module.info); [system-status/module.info](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/system-status/module.info); [system-status/system-status-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/system-status/system-status-lib.pl); [system-status/system_info.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/system-status/system_info.pl); [system-status/recollect.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/system-status/recollect.cgi).

**JSONL IDs:** <code>WM.SYS.SYSTEM_STATUS.VIEW</code>, <code>WM.SYS.SYSTEM_STATUS.OBSERVE</code>, <code>WM.SYS.SYSTEM_STATUS.CONFIGURE</code>, <code>WM.SYS.SYSTEM_STATUS.MUTATE</code>.

<a id="module-systemd"></a>

### systemd — Systemd Services and Units

| Surface | Exact fields or actions |
| --- | --- |
| State fields | unit ID/type/scope/owner; description; load/file/active/sub states; MainPID; fragment path; drop-in paths; dependencies; timer/socket/path trigger; service exec/restart/security/resource properties; user linger; manager reload-needed flag |
| View | List services, timers, sockets, paths, targets, mount/automount/swap, slices/scopes, devices and user units<br>Inspect detailed properties and dependency tree<br>Distinguish vendor, local, generated and transient provenance<br>Inventory drop-ins and journal context |
| Observe | Read bounded recent unit journal entries, optionally current boot |
| Configure | Create or edit persistent service, timer, socket, path, target, slice, mount, automount or swap unit<br>Create, edit or delete override drop-in<br>Edit enumerated unit files manually<br>Enable, disable, mask or unmask unit<br>Change user linger policy |
| Mutate | Start, stop or restart unit where supported<br>Reload system or user manager after file changes<br>Start user manager when enabling linger<br>Delete eligible persistent unit definition |

**Reference mechanism:** systemctl/loginctl/journalctl and optional systemd-analyze verify; typed form/file handling.

**Relations:** unit-dependency; timer-activates-unit; socket-activates-unit; path-activates-unit; unit-process; unit-journal; unit-fragment; user-manager.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** System manager control requires root or polkit authorization; user-manager access must use the selected Unix principal.

**Qualification:** System managers expose nine creatable persistent types. User managers expose service/timer/socket/path/target/slice only. Generated and transient definitions remain read-only. Verification skips external analyzer when unavailable.

**Evidence:** [official article](https://webmin.com/docs/modules/systemd-services-and-units/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/systemd-services-and-units.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/module.info); [systemd/systemd-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/systemd-lib.pl); [systemd/mass_units.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/mass_units.cgi); [systemd/save_unit.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/save_unit.cgi); [systemd/save_manual.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/save_manual.cgi); [systemd/dropins.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/dropins.cgi); [systemd/set_linger.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/set_linger.cgi).

**JSONL IDs:** <code>WM.SYS.SYSTEMD.VIEW</code>, <code>WM.SYS.SYSTEMD.OBSERVE</code>, <code>WM.SYS.SYSTEMD.CONFIGURE</code>, <code>WM.SYS.SYSTEMD.MUTATE</code>.

<a id="module-useradmin"></a>

### useradmin — Users and Groups

| Surface | Exact fields or actions |
| --- | --- |
| State fields | username/UID; group/GID and supplementary members; real name; home; shell; password/lock/expiry policy (proposed export excludes credential material); account source; current session; recent login; optional SSH public key; batch result |
| View | List and search local users and groups<br>Inspect current and recent logins<br>Export authorized account/group records |
| Configure | Create or edit user/group and memberships<br>Set shell, home, account expiry and password-aging policy<br>Set public SSH key<br>Batch create, modify or delete accounts/groups |
| Mutate | Delete account with separate home deletion choice<br>Create/move home and copy skeleton<br>Change ownership for changed UID/GID<br>Invoke other-module synchronization hooks (reference only) |

**Reference mechanism:** platform passwd/group/shadow or directory provider edits, file locks, NSS invalidation and side-effect hooks.

**Relations:** user-group; user-home; user-session; session-process; user-ssh-public-key; identity-provider.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Public identity fields may be readable unprivileged. Account mutation, password changes and protected attributes require dedicated privilege.

**Evidence:** [official article](https://webmin.com/docs/modules/users-and-groups/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/users-and-groups.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/module.info); [useradmin/user-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/user-lib.pl); [useradmin/linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/linux-lib.pl); [useradmin/macos-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/macos-lib.pl); [useradmin/save_user.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/save_user.cgi); [useradmin/save_group.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/save_group.cgi); [useradmin/delete_user.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/delete_user.cgi); [useradmin/list_who.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/list_who.cgi); [useradmin/list_logins.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/list_logins.cgi); [useradmin/batch_exec.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/useradmin/batch_exec.cgi).

**JSONL IDs:** <code>WM.SYS.USERADMIN.VIEW</code>, <code>WM.SYS.USERADMIN.CONFIGURE</code>, <code>WM.SYS.USERADMIN.MUTATE</code>.

<a id="module-zones"></a>

### zones — Solaris Zones

| Surface | Exact fields or actions |
| --- | --- |
| State fields | zone ID/name/brand/path; configured/installed/running state; IP/network resource; inherited package directory; mounted filesystem; attributes; resource-control limits; CPU pool; sysid settings |
| View | List Solaris zones and inspect zone resources/state<br>Relate zones to interfaces, filesystems and accounts |
| Configure | Create or edit zone definition<br>Add, edit or delete network, filesystem, package-directory, attribute and resource-control resource<br>Set hostname, timezone and other initial identity settings |
| Mutate | Install, boot, halt, reboot, uninstall or delete zone where state permits<br>Install Webmin into zone (reference only; not a typed Broker goal) |

**Reference mechanism:** zonecfg/zoneadm and zone setup/installation commands.

**Relations:** zone-host; zone-interface; zone-filesystem; zone-resource-control; zone-brand.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/help/intro.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/module.info); [zones/zones-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/zones-lib.pl); [zones/forms-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/forms-lib.pl); [zones/create_zone.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/create_zone.cgi); [zones/save_zone.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/save_zone.cgi); [zones/save_net.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/save_net.cgi); [zones/save_fs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/save_fs.cgi); [zones/save_rctl.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/zones/save_rctl.cgi).

**JSONL IDs:** <code>WM.SYS.ZONES.VIEW</code>, <code>WM.SYS.ZONES.CONFIGURE</code>, <code>WM.SYS.ZONES.MUTATE</code>.

## Hardware details — 14 modules

<a id="module-bsdfdisk"></a>

### bsdfdisk — Partitions on Local Disks

| Surface | Exact fields or actions |
| --- | --- |
| State fields | FreeBSD disk; slice/partition; GPT/MBR/BSD label; sector bounds/size/type; boot role; mount use; filesystem label; ZFS pool membership; dataset/zvol origin |
| View | Inspect FreeBSD disks, slices, partitions, labels and mounted/boot/ZFS use |
| Configure | Create, modify or delete slice or partition<br>Set slice/partition label<br>Choose supported filesystem options |
| Mutate | Initialize disklabel/slice<br>Create or check supported filesystem<br>Create ZFS dataset or zvol within detected owning pool |

**Reference mechanism:** FreeBSD gpart or fdisk/disklabel; filesystem, GEOM/ZFS metadata and commands.

**Relations:** disk-slice-partition; partition-label; block-ZFS-pool; pool-dataset/zvol.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Generic partition documentation covers other-OS context. FreeBSD implementation uses gpart or legacy fdisk/disklabel and ZFS commands, not Linux fdisk semantics.

**Evidence:** [official article](https://webmin.com/docs/modules/partitions-on-local-disks/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/partitions-on-local-disks.md); [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/help/intro.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/module.info); [bsdfdisk/bsdfdisk-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/bsdfdisk-lib.pl); [bsdfdisk/create_slice.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/create_slice.cgi); [bsdfdisk/save_part.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/save_part.cgi); [bsdfdisk/newfs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/newfs.cgi); [bsdfdisk/fsck.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/fsck.cgi); [bsdfdisk/zfs_create.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/zfs_create.cgi); [bsdfdisk/zvol_create.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdfdisk/zvol_create.cgi).

**JSONL IDs:** <code>WM.SYS.BSDFDISK.VIEW</code>, <code>WM.SYS.BSDFDISK.CONFIGURE</code>, <code>WM.SYS.BSDFDISK.MUTATE</code>.

<a id="module-fdisk"></a>

### fdisk — Partitions on Local Disks

| Surface | Exact fields or actions |
| --- | --- |
| State fields | disk model/geometry/sector size; table type; partition number/type/start/end/size/flags; filesystem/label/UUID; mount/LVM/RAID use; reboot-required; hdparm capability; device identity |
| View | List local disks and partitions with use/availability<br>Inspect partition table and filesystem metadata<br>Inspect supported disk power/performance options |
| Configure | Create, delete or change partition type/name/label<br>Replace partition-table type<br>Set supported filesystem tuning options<br>Set supported hdparm options |
| Mutate | Create filesystem on selected partition<br>Check/repair supported unmounted filesystem<br>Apply disk tuning<br>Blink device activity where supported<br>Reboot separately when partition reread requires it |

**Reference mechanism:** procfs/sysfs discovery, parted/fdisk/sfdisk, mkfs/fsck/tune2fs/hdparm and device activity helpers.

**Relations:** disk-partition; partition-filesystem; partition-holder; partition-RAID; partition-LVM.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/partitions-on-local-disks/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/partitions-on-local-disks.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/module.info); [fdisk/fdisk-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/fdisk-lib.pl); [fdisk/save_part.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/save_part.cgi); [fdisk/relabel.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/relabel.cgi); [fdisk/mkfs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/mkfs.cgi); [fdisk/fsck.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/fsck.cgi); [fdisk/tunefs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/tunefs.cgi); [fdisk/apply_hdparm.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/apply_hdparm.cgi); [fdisk/blink.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fdisk/blink.cgi).

**JSONL IDs:** <code>WM.SYS.FDISK.VIEW</code>, <code>WM.SYS.FDISK.CONFIGURE</code>, <code>WM.SYS.FDISK.MUTATE</code>.

<a id="module-format"></a>

### format — Partitions on Local Disks

| Surface | Exact fields or actions |
| --- | --- |
| State fields | Solaris disk/device; VTOC partition; tag/flag; start/end geometry; mounted/metadevice use; filesystem type |
| View | Inspect Solaris disks, VTOC partitions and device use |
| Configure | Edit partition bounds, tag or flags<br>Copy supported partition layout<br>Set filesystem tuning options |
| Mutate | Create filesystem<br>Run supported check/repair or tuning operation |

**Reference mechanism:** Solaris format/VTOC and newfs/fsck/tuning commands.

**Relations:** Solaris-disk-VTOC-partition; partition-filesystem; partition-metadevice.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/partitions-on-local-disks/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/partitions-on-local-disks.md); [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/format/help/help.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/format/module.info); [format/format-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/format/format-lib.pl); [format/save_part.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/format/save_part.cgi); [format/newfs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/format/newfs.cgi); [format/fsck.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/format/fsck.cgi); [format/tunefs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/format/tunefs.cgi).

**JSONL IDs:** <code>WM.SYS.FORMAT.VIEW</code>, <code>WM.SYS.FORMAT.CONFIGURE</code>, <code>WM.SYS.FORMAT.MUTATE</code>.

<a id="module-grub2"></a>

### grub2 — GRUB 2 Boot Loader

| Surface | Exact fields or actions |
| --- | --- |
| State fields | boot mode/Secure Boot; defaults/scripts/generated menu/env/BLS path; generated/custom entry ID/title/submenu/kernel/initrd/options; default/saved/next entry; BLS kernel-option source; regenerate-needed; install target/platform/EFI directory |
| View | Inspect boot loader paths, generated menu, BLS and custom entries<br>Distinguish configured, saved and one-time boot selection<br>Inspect missing-tool and Secure Boot warnings |
| Configure | Edit default entry, timeout/style, kernel arguments and recovery/OS-prober policy<br>Add, edit, reorder or delete custom menu entry<br>Set GRUB superuser and PBKDF2 password protection<br>Configure terminal, graphics, colors, theme and background<br>Manually edit allowed GRUB files |
| Mutate | Generate menu into sibling temporary file and replace only after successful checks<br>Set default or one-time boot entry<br>Install GRUB with explicit disk/UEFI options and confirmation<br>Import supported local/URL theme source (reference only) |

**Reference mechanism:** GRUB/BLS/default/env file parsing, grub-mkconfig/script-check/install/set-default/reboot and optional grubby.

**Relations:** boot-entry-kernel; boot-entry-initrd; boot-entry-BLS; boot-config-generated-from; EFI-loader-device.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Security config often protected; write/control needs separately scoped root or service authority.

**Qualification:** GRUB 2 is current standard module. GRUB Legacy documentation remains in docs but no corresponding current grub module appears in this pinned manifest. No generic kernel-management API follows from editing boot arguments.

**Evidence:** [official article](https://webmin.com/docs/modules/grub-2-boot-loader/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/grub-2-boot-loader.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/module.info); [grub2/grub2-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/grub2-lib.pl); [grub2/save_defaults.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/save_defaults.cgi); [grub2/save_custom.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/save_custom.cgi); [grub2/save_security.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/save_security.cgi); [grub2/save_theme.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/save_theme.cgi); [grub2/generate.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/generate.cgi); [grub2/install.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/install.cgi); [grub2/reboot_once.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/reboot_once.cgi); [grub2/set_default.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/set_default.cgi).

**JSONL IDs:** <code>WM.SYS.GRUB2.VIEW</code>, <code>WM.SYS.GRUB2.CONFIGURE</code>, <code>WM.SYS.GRUB2.MUTATE</code>.

<a id="module-hardware-info"></a>

### hardware-info — Hardware Information

| Surface | Exact fields or actions |
| --- | --- |
| State fields | host/kernel/architecture; DMI system/board/chassis/BIOS identity; usable memory/CPU topology; firmware mode/Secure Boot/TPM presence; PCI BDF/vendor/device/class; USB bus/device/vendor/product; whole-block model/serial/WWID/capacity/transport; interface link/counters; hwmon temperature/fan/voltage/current/power; driver/module/modalias; module state/refcount/taint/version/parameters/holders |
| View | Read system, firmware and security-hardware summary<br>Enumerate PCI, USB, block, network, CPU and sensor devices<br>Inspect bound driver and kernel module metadata<br>Resolve friendly IDs through installed PCI/USB databases |

**Reference mechanism:** Direct sysfs/procfs and PCI/USB ID database reads; optional modinfo.

**Relations:** hardware-bus-device; device-driver; driver-kernel-module; CPU-socket/core; sensor-device; block-transport.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Device inventory reads sysfs/procfs directly. Optional modinfo enriches kernel module metadata; do not call entire module strictly command-free. Module has no hardware mutation actions.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hardware-info/help/intro.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hardware-info/module.info); [hardware-info/hardware-info-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hardware-info/hardware-info-lib.pl); [hardware-info/module.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hardware-info/module.cgi); [hardware-info/view.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hardware-info/view.cgi).

**JSONL IDs:** <code>WM.SYS.HARDWARE_INFO.VIEW</code>.

<a id="module-iscsi-client"></a>

### iscsi-client — iSCSI Client

| Surface | Exact fields or actions |
| --- | --- |
| State fields | initiator IQN; discovery portal/port; target IQN; session/connection; network iface; SCSI block devices; mount/LVM/RAID users; CHAP mode; timeouts/startup policy |
| View | Inspect iSCSI sessions, target portals, attached devices and local users<br>Discover targets on explicit portal<br>List initiator network interfaces |
| Configure | Set initiator identity, CHAP policy and timeouts<br>Create or delete initiator interface<br>Set connection startup/boot policy |
| Mutate | Login/connect selected target<br>Logout and delete selected connection after checking users |

**Reference mechanism:** iscsiadm discovery/session/node/iface commands and initiator configuration.

**Relations:** initiator-session; session-target-portal; session-iface; session-block-device; block-mount/LVM/RAID.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/iscsi-client/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/iscsi-client.md); [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-client/help/intro.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-client/module.info); [iscsi-client/iscsi-client-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-client/iscsi-client-lib.pl); [iscsi-client/add_conn.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-client/add_conn.cgi); [iscsi-client/delete_conns.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-client/delete_conns.cgi); [iscsi-client/save_auth.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-client/save_auth.cgi); [iscsi-client/save_timeout.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-client/save_timeout.cgi); [iscsi-client/add_iface.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-client/add_iface.cgi).

**JSONL IDs:** <code>WM.SYS.ISCSI_CLIENT.VIEW</code>, <code>WM.SYS.ISCSI_CLIENT.CONFIGURE</code>, <code>WM.SYS.ISCSI_CLIENT.MUTATE</code>.

<a id="module-iscsi-server"></a>

### iscsi-server — iSCSI Server

| Surface | Exact fields or actions |
| --- | --- |
| State fields | netbsd-iscsi extent/path/offset/length; combined device; target IQN; target-device mapping; authorized hosts/users; service state |
| View | Inspect exported devices, extents, target names, sizes and credentials references |
| Configure | Create, edit or delete backing extent/device, target or authorized user<br>Set target options and host access |
| Mutate | Start, stop or restart target service<br>Toggle startup at boot |

**Reference mechanism:** netbsd-iscsi config/extent/credential files and service commands.

**Relations:** export-target-device; combined-device-extent; extent-local-block; target-authorized-principal.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Boundary: netbsd-iscsi userspace target, not Linux LIO. Deep daemon detail is in webmin-server-applications.md.

**Evidence:** [official article](https://webmin.com/docs/modules/iscsi-server/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/iscsi-server.md); [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/help/intro.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/module.info); [iscsi-server/iscsi-server-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/iscsi-server-lib.pl); [iscsi-server/list_devices.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/list_devices.cgi); [iscsi-server/list_extents.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/list_extents.cgi); [iscsi-server/list_targets.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/list_targets.cgi); [iscsi-server/save_target.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/save_target.cgi); [iscsi-server/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/restart.cgi).

**JSONL IDs:** <code>WM.SYS.ISCSI_SERVER.VIEW</code>, <code>WM.SYS.ISCSI_SERVER.CONFIGURE</code>, <code>WM.SYS.ISCSI_SERVER.MUTATE</code>.

<a id="module-iscsi-target"></a>

### iscsi-target — iSCSI Target

| Surface | Exact fields or actions |
| --- | --- |
| State fields | IET target IQN; LUN backing path/type; incoming/outgoing CHAP references; allowed initiator/host; listen address; connection/timeouts; service state |
| View | Inspect IET targets, backing devices and access/auth policy |
| Configure | Create, edit or delete target<br>Set CHAP, listen, timeout and connection policy<br>Add, reorder or remove allowed-host entries |
| Mutate | Start, stop or restart IET service<br>Toggle startup at boot |

**Reference mechanism:** IET config/allow/auth files, ietadm/service lifecycle.

**Relations:** IET-target-LUN; LUN-local-block; target-initiator-allow; target-secret-reference.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Boundary: iscsitarget/ietadm backend, not generic modern Linux target administration.

**Evidence:** [official article](https://webmin.com/docs/modules/iscsi-target/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/iscsi-target.md); [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/help/intro.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/module.info); [iscsi-target/iscsi-target-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/iscsi-target-lib.pl); [iscsi-target/save_target.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/save_target.cgi); [iscsi-target/save_auth.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/save_auth.cgi); [iscsi-target/save_allow.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/save_allow.cgi); [iscsi-target/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/restart.cgi).

**JSONL IDs:** <code>WM.SYS.ISCSI_TARGET.VIEW</code>, <code>WM.SYS.ISCSI_TARGET.CONFIGURE</code>, <code>WM.SYS.ISCSI_TARGET.MUTATE</code>.

<a id="module-iscsi-tgtd"></a>

### iscsi-tgtd — iSCSI TGTd

| Surface | Exact fields or actions |
| --- | --- |
| State fields | TGT target IQN; backing-store path; aggregate size; incoming user; allowed initiator address; included config origin; daemon/boot state |
| View | List TGT targets with backing storage, size and access references |
| Configure | Create, edit or delete target<br>Edit configured target files and authentication/access definitions |
| Mutate | Start, stop or restart TGT daemon<br>Apply target definitions through target administration backend<br>Toggle startup at boot |

**Reference mechanism:** TGT config/include parser, tgtadm/tgt-admin and daemon lifecycle.

**Relations:** TGT-target-backing-store; target-initiator-address; target-credential-reference.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Boundary: tgtd/tgtadm/tgt-admin backend. No separate current published Webmin module article found in pinned docs; manifest and source supply evidence.

**Evidence:** [official manifest description; no dedicated guide in inspected set](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/module.info); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/module.info); [iscsi-tgtd/iscsi-tgtd-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/iscsi-tgtd-lib.pl); [iscsi-tgtd/index.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/index.cgi); [iscsi-tgtd/save_target.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/save_target.cgi); [iscsi-tgtd/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/restart.cgi).

**JSONL IDs:** <code>WM.SYS.ISCSI_TGTD.VIEW</code>, <code>WM.SYS.ISCSI_TGTD.CONFIGURE</code>, <code>WM.SYS.ISCSI_TGTD.MUTATE</code>.

<a id="module-lpadmin"></a>

### lpadmin — Printer Administration

| Surface | Exact fields or actions |
| --- | --- |
| State fields | printer name/location/description; device URI/remote queue; driver/options; enabled/accepting/default; class membership; queued job ID/owner/size/time; spooler state; cluster destination |
| View | List local and remote printers and classes<br>Inspect printer status, drivers and queued jobs |
| Configure | Create, edit or delete printer<br>Set device/remote server, driver/options and default<br>Enable or disable queue/job acceptance<br>Copy printer definition to cluster peers |
| Mutate | Cancel selected or all jobs<br>Submit test print<br>Start, stop or restart print scheduler |

**Reference mechanism:** CUPS lpstat/lpadmin/lpr/lprm or legacy print-stack commands and printer config files.

**Relations:** printer-queue; queue-print-job; print-job-user; printer-device/remote-endpoint; cluster-printer-definition.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Qualification:** Hardware-category boundary; deeper CUPS and legacy print-stack configuration belongs to webmin-server-applications.md.

**Evidence:** [official article](https://webmin.com/docs/modules/printer-administration/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/printer-administration.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/module.info); [lpadmin/lpadmin-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/lpadmin-lib.pl); [lpadmin/cups-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/cups-lib.pl); [lpadmin/save_printer.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/save_printer.cgi); [lpadmin/list_jobs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/list_jobs.cgi); [lpadmin/cancel_all.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/cancel_all.cgi); [lpadmin/cluster.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/cluster.cgi).

**JSONL IDs:** <code>WM.SYS.LPADMIN.VIEW</code>, <code>WM.SYS.LPADMIN.CONFIGURE</code>, <code>WM.SYS.LPADMIN.MUTATE</code>.

<a id="module-lvm"></a>

### lvm — Logical Volume Management

| Surface | Exact fields or actions |
| --- | --- |
| State fields | PV device/size/PE allocation; VG name/extent size/free space; LV UUID/name/size/permissions; stripes/mirrors; snapshot origin/COW; thin pool/data/metadata; filesystem and mount use |
| View | Inspect PV/VG/LV topology, allocation and filesystem use<br>Inspect snapshot, thin and RAID logical-volume relations |
| Configure | Initialize or remove PV<br>Create, extend, reduce, rename or delete VG<br>Create, rename, resize or delete LV<br>Change allocation, access or read-ahead policy |
| Mutate | Move allocated extents between PVs<br>Grow backing PV/partition where supported<br>Resize supported filesystem with LV<br>Create snapshot or merge snapshot rollback<br>Convert LVs to thin pool<br>Create thin or RAID LV<br>Create filesystem |

**Reference mechanism:** pvdisplay/vgdisplay/lvdisplay or old procfs; pv/vg/lv/dmsetup and filesystem commands.

**Relations:** PV-VG; VG-LV; LV-PV-extents; LV-filesystem; snapshot-origin; thin-LV-pool; thin-pool-metadata.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Reference parses pvdisplay/vgdisplay/lvdisplay or old procfs and runs LVM tools. Do not recommend obsolete liblvm2app or rewriting LVM metadata directly.

**Evidence:** [official article](https://webmin.com/docs/modules/logical-volume-management/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/logical-volume-management.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lvm/module.info); [lvm/lvm-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lvm/lvm-lib.pl); [lvm/save_pv.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lvm/save_pv.cgi); [lvm/save_vg.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lvm/save_vg.cgi); [lvm/save_lv.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lvm/save_lv.cgi); [lvm/pvmove.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lvm/pvmove.cgi); [lvm/thin_create.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lvm/thin_create.cgi); [lvm/raid_create.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lvm/raid_create.cgi).

**JSONL IDs:** <code>WM.SYS.LVM.VIEW</code>, <code>WM.SYS.LVM.CONFIGURE</code>, <code>WM.SYS.LVM.MUTATE</code>.

<a id="module-raid"></a>

### raid — Linux RAID

| Surface | Exact fields or actions |
| --- | --- |
| State fields | md device/UUID; level/chunk/layout; active/spare/faulty members; size/degraded/state; resync progress; mdadm config; monitoring/notification policy; initramfs relation |
| View | Inspect configured and live software RAID arrays, members and progress<br>Inspect monitoring and notification settings |
| Configure | Create array definition and choose RAID level/member devices<br>Change notification destination/program<br>Enable or disable array monitoring at boot |
| Mutate | Create/assemble, start or stop array<br>Add spare/member<br>Mark failed and remove member<br>Replace or remove detached member<br>Grow member count or convert supported level/layout<br>Set array read-write<br>Format array<br>Delete definition and zero member superblocks<br>Refresh initramfs when supported |

**Reference mechanism:** proc mdstat, mdadm detail/config plus mdadm create/manage/stop/grow/zero-superblock; initramfs update.

**Relations:** md-array-member; md-array-filesystem; md-array-resync; array-monitor-notification.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Creating and deleting arrays can destroy metadata. Kernel interfaces cover status and some operations, but persistent superblocks and initramfs still require deliberate provider support.

**Evidence:** [official article](https://webmin.com/docs/modules/linux-raid/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/linux-raid.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/raid/module.info); [raid/raid-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/raid/raid-lib.pl); [raid/create_raid.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/raid/create_raid.cgi); [raid/save_raid.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/raid/save_raid.cgi); [raid/save_mdadm.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/raid/save_mdadm.cgi); [raid/view_raid.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/raid/view_raid.cgi).

**JSONL IDs:** <code>WM.SYS.RAID.VIEW</code>, <code>WM.SYS.RAID.CONFIGURE</code>, <code>WM.SYS.RAID.MUTATE</code>.

<a id="module-smart-status"></a>

### smart-status — SMART Drive Status

| Surface | Exact fields or actions |
| --- | --- |
| State fields | device/subdisk/controller selector; model/serial/firmware; overall health; SMART attributes/thresholds/raw values; capabilities; temperature; error/self-test logs; protocol availability |
| View | Discover direct and supported RAID-controller disks<br>Read health, attributes and self-test status through smartctl |
| Observe | Provide SMART health monitor to status module |
| Mutate | Start supported short self-test<br>Start supported extended self-test<br>Start supported offline data collection |

**Reference mechanism:** smartctl per-drive/controller queries and supported self-test/offline commands.

**Relations:** physical-drive-health; drive-controller-subdisk; drive-selftest.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Helper branches include some device-specific abort commands; action.cgi exposes short/extended/offline choices, not a general explicit cancel endpoint. SMART reads can wake sleeping disks.

**Evidence:** [official article](https://webmin.com/docs/modules/smart-drive-status/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/smart-drive-status.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smart-status/module.info); [smart-status/smart-status-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smart-status/smart-status-lib.pl); [smart-status/action.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smart-status/action.cgi); [smart-status/status_monitor.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smart-status/status_monitor.pl).

**JSONL IDs:** <code>WM.SYS.SMART_STATUS.VIEW</code>, <code>WM.SYS.SMART_STATUS.OBSERVE</code>, <code>WM.SYS.SMART_STATUS.MUTATE</code>.

<a id="module-time"></a>

### time — System Time

| Surface | Exact fields or actions |
| --- | --- |
| State fields | system time; RTC time/UTC-local interpretation; timezone; configured time servers; scheduled synchronization; supported sync backend |
| View | Inspect system/hardware clock and timezone<br>List valid zoneinfo timezones |
| Observe | Run configured periodic time synchronization |
| Configure | Set timezone<br>Configure synchronization servers, schedule and hardware-clock follow behavior |
| Mutate | Set system or hardware time<br>Copy system clock to RTC or RTC to system<br>Synchronize now using detected backend |

**Reference mechanism:** date/hwclock/zoneinfo edits, ntpdate/sntp or chrony/timesyncd restart/makestep with optional port-37 fallback.

**Relations:** host-clock; clock-timezone; clock-sync-provider; wall-time-monotonic-event.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Security config often protected; write/control needs separately scoped root or service authority.

**Qualification:** Reference tries ntpdate/sntp, chrony/timesyncd service control and optional legacy port-37 fallback. Do not copy unauthenticated time fallback or equate a restart with verified synchronization.

**Evidence:** [official article](https://webmin.com/docs/modules/system-time/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/system-time.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/time/module.info); [time/time-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/time/time-lib.pl); [time/linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/time/linux-lib.pl); [time/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/time/apply.cgi); [time/save_timezone.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/time/save_timezone.cgi).

**JSONL IDs:** <code>WM.SYS.TIME.VIEW</code>, <code>WM.SYS.TIME.OBSERVE</code>, <code>WM.SYS.TIME.CONFIGURE</code>, <code>WM.SYS.TIME.MUTATE</code>.

## Networking details — 29 modules

<a id="module-adsl-client"></a>

### adsl-client — ADSL Client

| Surface | Exact fields or actions |
| --- | --- |
| State fields | Ethernet device; PPPoE user/secret reference; demand timeout; DNS policy; connect timeout; MSS clamp; firewall profile; assigned IP; startup state |
| View | Inspect RP-PPPoE connection settings and assigned IP |
| Configure | Set interface, user/credential reference and DNS policy<br>Set demand/connect timeouts, MSS and firewall option<br>Set boot activation |
| Mutate | Start or stop PPPoE connection |

**Reference mechanism:** RP-PPPoE config and PAP secret edits; adsl/pppoe start/stop/status commands.

**Relations:** PPPoE-profile-interface; PPP-session-IP; connection-secret-reference.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/adsl-client/help/intro.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/adsl-client/module.info); [adsl-client/adsl-client-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/adsl-client/adsl-client-lib.pl); [adsl-client/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/adsl-client/save.cgi); [adsl-client/start.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/adsl-client/start.cgi); [adsl-client/stop.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/adsl-client/stop.cgi); [adsl-client/bootup.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/adsl-client/bootup.cgi).

**JSONL IDs:** <code>WM.SYS.ADSL_CLIENT.VIEW</code>, <code>WM.SYS.ADSL_CLIENT.CONFIGURE</code>, <code>WM.SYS.ADSL_CLIENT.MUTATE</code>.

<a id="module-bandwidth"></a>

### bandwidth — Bandwidth Monitoring

| Surface | Exact fields or actions |
| --- | --- |
| State fields | interface; direction; source/destination host; port/service; protocol; hourly/daily time bucket; bytes/packets; firewall backend; accounting/log rule state |
| View | Report traffic by host, port, protocol, direction and time interval |
| Observe | Collect firewall-generated packet log records<br>Rotate and aggregate bandwidth records on schedule |
| Configure | Choose accounting interface/backend and retention/rotation settings |
| Mutate | Install required firewall logging rules and syslog/cron integration<br>Remove monitoring rules/integration<br>Rotate accounting data now |

**Reference mechanism:** Firewall LOG rule provisioning, syslog parsing, cron rotation and aggregate files.

**Relations:** traffic-bucket-interface; traffic-flow-endpoints; traffic-port-protocol; collector-firewall-rule.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Live link/route metadata usually readable; configuration needs CAP_NET_ADMIN, root or manager polkit authorization.

**Qualification:** Not passive monitoring: setup writes firewall logging rules, logging config and scheduled jobs. Proposed host counters do not by themselves reproduce per-host/per-port attribution.

**Evidence:** [official article](https://webmin.com/docs/modules/bandwidth-monitoring/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/bandwidth-monitoring.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bandwidth/module.info); [bandwidth/bandwidth-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bandwidth/bandwidth-lib.pl); [bandwidth/setup.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bandwidth/setup.cgi); [bandwidth/rotate.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bandwidth/rotate.pl); [bandwidth/index.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bandwidth/index.cgi); [bandwidth/turnoff.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bandwidth/turnoff.cgi).

**JSONL IDs:** <code>WM.SYS.BANDWIDTH.VIEW</code>, <code>WM.SYS.BANDWIDTH.OBSERVE</code>, <code>WM.SYS.BANDWIDTH.CONFIGURE</code>, <code>WM.SYS.BANDWIDTH.MUTATE</code>.

<a id="module-bsdexports"></a>

### bsdexports — NFS Exports

| Surface | Exact fields or actions |
| --- | --- |
| State fields | export directories; client host/network/netmask; maproot/mapall/security options; source line; mountd state |
| View | Inspect BSD/macOS-family export file entries and options |
| Configure | Create, edit or delete export definition<br>Configure client restrictions and user mapping options |
| Mutate | Reload or restart mountd through platform-specific configured path |

**Reference mechanism:** BSD exports parser and mountd reload/restart.

**Relations:** BSD-export-directory; export-client; export-identity-map.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/nfs-exports/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nfs-exports.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdexports/module.info); [bsdexports/bsdexports-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdexports/bsdexports-lib.pl); [bsdexports/save_export.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdexports/save_export.cgi); [bsdexports/restart_mountd.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bsdexports/restart_mountd.cgi).

**JSONL IDs:** <code>WM.SYS.BSDEXPORTS.VIEW</code>, <code>WM.SYS.BSDEXPORTS.CONFIGURE</code>, <code>WM.SYS.BSDEXPORTS.MUTATE</code>.

<a id="module-dfsadmin"></a>

### dfsadmin — NFS Shares

| Surface | Exact fields or actions |
| --- | --- |
| State fields | shared path; resource name; filesystem type; description; share options; active/boot state; dfstab origin |
| View | Inspect Solaris/UnixWare persistent NFS shares |
| Configure | Create, edit or delete share and options |
| Mutate | Apply configured shares through share/shareall lifecycle |

**Reference mechanism:** dfstab/share parser and share/shareall apply.

**Relations:** dfstab-share-filesystem; share-client-policy.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/nfs-exports/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nfs-exports.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dfsadmin/module.info); [dfsadmin/dfs-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dfsadmin/dfs-lib.pl); [dfsadmin/save_share.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dfsadmin/save_share.cgi); [dfsadmin/restart_sharing.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dfsadmin/restart_sharing.cgi).

**JSONL IDs:** <code>WM.SYS.DFSADMIN.VIEW</code>, <code>WM.SYS.DFSADMIN.CONFIGURE</code>, <code>WM.SYS.DFSADMIN.MUTATE</code>.

<a id="module-exports"></a>

### exports — NFS Exports

| Surface | Exact fields or actions |
| --- | --- |
| State fields | directory; client host/netgroup/network; export options; active/comment state; source line range; NFS version capability; export service state |
| View | List Linux/AIX NFS export definitions and client access options |
| Configure | Create, edit, deactivate or delete export<br>Set read/write, root squash/anonymous IDs, sync, security and host/network policy where supported |
| Mutate | Apply exports with configured exportfs/restart path<br>Start required export services when needed |

**Reference mechanism:** exports parser, exportfs or configured restart command.

**Relations:** NFS-export-directory; export-client-selector; export-auth-policy; export-filesystem.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/nfs-exports/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nfs-exports.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/exports/module.info); [exports/exports-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/exports/exports-lib.pl); [exports/save_export.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/exports/save_export.cgi); [exports/restart_mountd.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/exports/restart_mountd.cgi).

**JSONL IDs:** <code>WM.SYS.EXPORTS.VIEW</code>, <code>WM.SYS.EXPORTS.CONFIGURE</code>, <code>WM.SYS.EXPORTS.MUTATE</code>.

<a id="module-fail2ban"></a>

### fail2ban — Fail2Ban Intrusion Detector

| Surface | Exact fields or actions |
| --- | --- |
| State fields | jail name/enabled; effective conf/local origin; filter/action references; watched log/journal match; fail counts; banned counts/IPs; bantime/findtime/maxretry; incremental ban parameters; service/boot state |
| View | Inspect effective jails, filters, actions and default settings<br>Inspect active jail statistics and blocked IPs |
| Configure | Create, edit or delete jail/filter/action<br>Set detection windows/retry and supported incremental ban options<br>Edit enumerated manual config while preserving local overrides |
| Mutate | Unban selected IP<br>Unban/reload selected jail<br>Start, stop, restart or set daemon boot activation |

**Reference mechanism:** conf/local merger, filter/action/jail edits and fail2ban-client/server commands.

**Relations:** jail-filter; jail-action; jail-log-source; jail-ban-IP; ban-firewall-owner.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Security config often protected; write/control needs separately scoped root or service authority.

**Qualification:** Action definitions can execute commands with service authority. Configuration editing is code execution risk, not merely data entry.

**Evidence:** [official article](https://webmin.com/docs/modules/fail2ban-intrusion-detector/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/fail2ban-intrusion-detector.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/module.info); [fail2ban/fail2ban-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/fail2ban-lib.pl); [fail2ban/save_jail.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/save_jail.cgi); [fail2ban/save_filter.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/save_filter.cgi); [fail2ban/save_action.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/save_action.cgi); [fail2ban/list_status.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/list_status.cgi); [fail2ban/jail_blocks.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/jail_blocks.cgi); [fail2ban/unblock_jailed_ip.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/unblock_jailed_ip.cgi); [fail2ban/unblock_jail.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/unblock_jail.cgi).

**JSONL IDs:** <code>WM.SYS.FAIL2BAN.VIEW</code>, <code>WM.SYS.FAIL2BAN.CONFIGURE</code>, <code>WM.SYS.FAIL2BAN.MUTATE</code>.

<a id="module-firewall"></a>

### firewall — Linux Firewall (iptables)

| Surface | Exact fields or actions |
| --- | --- |
| State fields | IPv4 table/chain; chain policy; ordered match/target rule; source/destination/protocol/ports/interfaces; connection-state and extension attributes; counters; active versus saved rules; persistence path; external firewall owner; cluster peers |
| View | Inspect IPv4 filter/NAT/mangle and other available iptables tables<br>Inspect ordered rules, chain policy and active/saved drift |
| Configure | Create or delete user chain<br>Add, edit, move or delete rule<br>Set base-chain policy<br>Configure allow/drop/reject, logging, forwarding, masquerade/SNAT/DNAT/redirect<br>Set startup and cluster copy/apply policy |
| Mutate | Validate saved rules through iptables-restore --test<br>Apply saved rules<br>Revert saved configuration to active rules<br>Enable startup integration<br>Copy or apply rules across configured cluster peers |

**Reference mechanism:** iptables-save/restore and file parsers, restore --test, distro persistence and Webmin RPC fanout.

**Relations:** table-chain-rule; rule-interface; rule-port; rule-conntrack; firewall-config-owner; cluster-ruleset-target.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Runtime firewall reads and writes depend on namespace, root/CAP_NET_ADMIN and manager authorization.

**Qualification:** Reference has direct/live and saved modes, distro persistence adapters, before/after shell hooks and preservation logic for fail2ban f2b chains. Do not replicate broad root shell hooks.

**Evidence:** [official article](https://webmin.com/docs/modules/linux-firewall/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/linux-firewall.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/module.info); [firewall/firewall-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/firewall-lib.pl); [firewall/save_rule.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/save_rule.cgi); [firewall/save_policy.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/save_policy.cgi); [firewall/move.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/move.cgi); [firewall/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/apply.cgi); [firewall/unapply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/unapply.cgi); [firewall/cluster.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/cluster.cgi).

**JSONL IDs:** <code>WM.SYS.FIREWALL.VIEW</code>, <code>WM.SYS.FIREWALL.CONFIGURE</code>, <code>WM.SYS.FIREWALL.MUTATE</code>.

<a id="module-firewall6"></a>

### firewall6 — Linux Firewall (ip6tables)

| Surface | Exact fields or actions |
| --- | --- |
| State fields | IPv6 table/chain/policy; IPv6 source/destination; protocol/ports/interfaces; ordered rules and counters; live/saved state; persistence/cluster settings |
| View | Inspect ip6tables rules and saved/live state |
| Configure | Create, edit, reorder or delete IPv6 rules and chains<br>Set chain policy and supported IPv6 match/target options |
| Mutate | Validate and apply saved IPv6 rules<br>Capture active rules back to saved config<br>Enable boot integration or copy/apply to peers |

**Reference mechanism:** Shared firewall implementation with ip6tables save/restore and IPv6 parser.

**Relations:** IPv6-table-chain-rule; rule-interface; ruleset-persistence.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Runtime firewall reads and writes depend on namespace, root/CAP_NET_ADMIN and manager authorization.

**Qualification:** Separate standard module sharing firewall implementation. Documentation discusses IPv4 and is not a claim that every NAT/extension feature exists identically on IPv6.

**Evidence:** [official article](https://webmin.com/docs/modules/linux-firewall/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/linux-firewall.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall6/module.info); [firewall6/module.info](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall6/module.info); [firewall/firewall-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/firewall-lib.pl); [firewall/firewall6-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/firewall6-lib.pl); [firewall/save_rule6.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/save_rule6.cgi).

**JSONL IDs:** <code>WM.SYS.FIREWALL6.VIEW</code>, <code>WM.SYS.FIREWALL6.CONFIGURE</code>, <code>WM.SYS.FIREWALL6.MUTATE</code>.

<a id="module-firewalld"></a>

### firewalld — FirewallD

| Surface | Exact fields or actions |
| --- | --- |
| State fields | zone/default zone; services and port definitions; ports/ranges/protocols; forward ports; interface bindings; sources; rich/direct rules; runtime/permanent state; boot/running state |
| View | Inspect permanent and runtime zones, services, ports and interface assignments<br>List rich/direct rules and service definitions |
| Configure | Create or delete zone<br>Set default zone<br>Add/edit/remove allowed port/service/forward<br>Assign selected or all interfaces<br>Add/remove supported rich/direct rule<br>Manually edit configured files |
| Mutate | Apply persistent configuration through reference service restart path<br>Start or stop firewall service<br>Set boot activation<br>Restart configured dependent services |

**Reference mechanism:** firewall-cmd --permanent/list commands, config files and init service restart.

**Relations:** firewalld-zone-interface; zone-service; service-port; zone-source; zone-rich-rule; runtime-permanent-config.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Runtime firewall reads and writes depend on namespace, root/CAP_NET_ADMIN and manager authorization.

**Qualification:** Docs label Reload FirewallD; inspected apply_firewalld calls init::restart_action and then dependent-service restarts. Native proposal uses documented firewalld D-Bus reload/check methods, with exact lifecycle visible. Direct D-Bus interface is deprecated upstream.

**Evidence:** [official article](https://webmin.com/docs/modules/firewalld/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/firewalld.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/module.info); [firewalld/firewalld-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/firewalld-lib.pl); [firewalld/save_port.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/save_port.cgi); [firewalld/save_serv.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/save_serv.cgi); [firewalld/save_forward.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/save_forward.cgi); [firewalld/save_rules.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/save_rules.cgi); [firewalld/save_ifaces.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/save_ifaces.cgi); [firewalld/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/restart.cgi).

**JSONL IDs:** <code>WM.SYS.FIREWALLD.VIEW</code>, <code>WM.SYS.FIREWALLD.CONFIGURE</code>, <code>WM.SYS.FIREWALLD.MUTATE</code>.

<a id="module-hpuxexports"></a>

### hpuxexports — NFS Exports

| Surface | Exact fields or actions |
| --- | --- |
| State fields | export path; root/access/read-write clients; anonymous identity; NFS/security options; export file origin |
| View | Inspect HP-UX export definitions and identity/security options |
| Configure | Create, modify or delete export and host restrictions |
| Mutate | Apply exports or restart configured export services |

**Reference mechanism:** HP-UX exports parser and configured exportfs/mountd restart.

**Relations:** HPUX-export-filesystem; export-client; export-anonymous-user.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/nfs-exports/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nfs-exports.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hpuxexports/module.info); [hpuxexports/hpuxexports-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hpuxexports/hpuxexports-lib.pl); [hpuxexports/hpux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hpuxexports/hpux-lib.pl); [hpuxexports/save_export.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hpuxexports/save_export.cgi); [hpuxexports/restart_exporting.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/hpuxexports/restart_exporting.cgi).

**JSONL IDs:** <code>WM.SYS.HPUXEXPORTS.VIEW</code>, <code>WM.SYS.HPUXEXPORTS.CONFIGURE</code>, <code>WM.SYS.HPUXEXPORTS.MUTATE</code>.

<a id="module-idmapd"></a>

### idmapd — idmapd daemon

| Surface | Exact fields or actions |
| --- | --- |
| State fields | NFSv4 domain; RPC pipefs directory; nobody user; nobody group; config file; daemon path |
| View | Inspect NFS identity-mapping domain and fallback principals |
| Configure | Set domain, pipefs directory and nobody mappings |
| Mutate | Apply configured rpc.idmapd reload/start command |

**Reference mechanism:** idmapd.conf editing and configured HUP/restart command.

**Relations:** NFS-domain-identity; NFS-idmap-user/group; idmapd-config.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Security config often protected; write/control needs separately scoped root or service authority.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/idmapd/help/domain.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/idmapd/module.info); [idmapd/idmapd-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/idmapd/idmapd-lib.pl); [idmapd/index.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/idmapd/index.cgi); [idmapd/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/idmapd/save.cgi).

**JSONL IDs:** <code>WM.SYS.IDMAPD.VIEW</code>, <code>WM.SYS.IDMAPD.CONFIGURE</code>, <code>WM.SYS.IDMAPD.MUTATE</code>.

<a id="module-inetd"></a>

### inetd — Network Services and Protocols

| Surface | Exact fields or actions |
| --- | --- |
| State fields | service name/aliases; port/protocol; socket type; enabled; wait policy; user/group; executable/args; rate/child limits; RPC program numbers; config origin |
| View | Inspect service/port/protocol and RPC mappings<br>Inspect inetd service launch and privilege settings |
| Configure | Create, edit, enable/disable or delete service and RPC mapping<br>Set program, arguments, user/group and supported connection limits |
| Mutate | Reload or restart inetd<br>Apply Solaris SMF-backed inet service change where selected |

**Reference mechanism:** inetd/services/protocols/rpc file edits; service HUP/restart or Solaris SMF adapter.

**Relations:** service-port/protocol; inetd-entry-process-command; inetd-entry-user; RPC-program.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Evidence:** [official article](https://webmin.com/docs/modules/network-services-and-protocols/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/network-services-and-protocols.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inetd/module.info); [inetd/inetd-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inetd/inetd-lib.pl); [inetd/inetd-generic-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inetd/inetd-generic-lib.pl); [inetd/inetd-solaris-10-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inetd/inetd-solaris-10-lib.pl); [inetd/save_serv.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inetd/save_serv.cgi); [inetd/save_rpc.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inetd/save_rpc.cgi); [inetd/restart_inetd.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/inetd/restart_inetd.cgi).

**JSONL IDs:** <code>WM.SYS.INETD.VIEW</code>, <code>WM.SYS.INETD.CONFIGURE</code>, <code>WM.SYS.INETD.MUTATE</code>.

<a id="module-ipfilter"></a>

### ipfilter — IPFilter Firewall

| Surface | Exact fields or actions |
| --- | --- |
| State fields | ordered inbound/outbound pass/block rules; interface; protocol/address/port; state/fragment/log options; NAT/rdr/map rule; active/saved state; boot script; cluster members |
| View | Inspect IPFilter saved/live rules and separate IPNAT mappings |
| Configure | Create, edit, reorder or delete filter/NAT rule<br>Configure state/log/NAT/redirect conditions<br>Set boot and cluster propagation behavior |
| Mutate | Apply or unapply rules and NAT configuration<br>Generate/remove boot integration<br>Copy/apply configuration to peers |

**Reference mechanism:** ipf/ipfstat/ipnat, filter/NAT config files and RPC copies.

**Relations:** IPFilter-rule-interface; IPNAT-translation; ruleset-cluster-target.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Runtime firewall reads and writes depend on namespace, root/CAP_NET_ADMIN and manager authorization.

**Qualification:** No standalone article or bundled help directory found in pinned documentation scope; official module.info provides description. Manifest allows Solaris or command-present environments, not proof of modern macOS availability.

**Evidence:** [official manifest description; no dedicated guide in inspected set](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfilter/module.info); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfilter/module.info); [ipfilter/ipfilter-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfilter/ipfilter-lib.pl); [ipfilter/save_rule.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfilter/save_rule.cgi); [ipfilter/save_nat.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfilter/save_nat.cgi); [ipfilter/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfilter/apply.cgi); [ipfilter/cluster.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfilter/cluster.cgi).

**JSONL IDs:** <code>WM.SYS.IPFILTER.VIEW</code>, <code>WM.SYS.IPFILTER.CONFIGURE</code>, <code>WM.SYS.IPFILTER.MUTATE</code>.

<a id="module-ipfw"></a>

### ipfw — BSD Firewall

| Surface | Exact fields or actions |
| --- | --- |
| State fields | numbered ordered rule; action; source/destination/protocol/ports/interfaces; counters; active/save file; boot and cluster setting; IPFW version |
| View | Inspect IPFW rules and optional counters |
| Configure | Create, edit, move or delete numbered firewall rule<br>Choose pass/deny/reject/log and supported conditions<br>Configure boot persistence and cluster peers |
| Mutate | Apply or disable rules<br>Copy and apply to cluster peers |

**Reference mechanism:** ipfw list/apply and rules files, rc/init persistence and RPC copies.

**Relations:** IPFW-ruleset-rule; rule-interface; ruleset-cluster-peer.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Runtime firewall reads and writes depend on namespace, root/CAP_NET_ADMIN and manager authorization.

**Qualification:** Manifest lists FreeBSD and macOS; modern macOS availability must be probed. No native macOS IPFW parity is assumed.

**Evidence:** [official manifest description; no dedicated guide in inspected set](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfw/module.info); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfw/module.info); [ipfw/ipfw-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfw/ipfw-lib.pl); [ipfw/save_rule.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfw/save_rule.cgi); [ipfw/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfw/apply.cgi); [ipfw/bootup.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfw/bootup.cgi); [ipfw/cluster.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipfw/cluster.cgi).

**JSONL IDs:** <code>WM.SYS.IPFW.VIEW</code>, <code>WM.SYS.IPFW.CONFIGURE</code>, <code>WM.SYS.IPFW.MUTATE</code>.

<a id="module-ipsec"></a>

### ipsec — IPsec VPN Configuration

| Surface | Exact fields or actions |
| --- | --- |
| State fields | connection/default stanza; left/right endpoint and subnet; identity/auth type; IKE/ESP policy; key lifetime/PFS; auto state; secret/key reference; public key/DNS representation; policy file; service state |
| View | Inspect IPsec connection/default configuration and public key<br>Inspect configured policy and secret references |
| Configure | Create, edit, delete, import or export connection<br>Set endpoints, subnets, identities, algorithms/lifetimes and auto behavior<br>Configure policy or secret reference<br>Generate supported key pair |
| Mutate | Bring selected connection up/down<br>Start, stop or restart IPsec daemon<br>Set startup behavior |

**Reference mechanism:** ipsec.conf/secrets/policy files, implementation-specific ipsec commands and service lifecycle.

**Relations:** IPsec-connection-endpoint; connection-subnet; connection-key-reference; connection-policy.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Security config often protected; write/control needs separately scoped root or service authority.

**Qualification:** Manifest longdesc names FreeSWAN; source also contains Libreswan-specific key handling. Do not infer support for every modern strongSwan/VICI configuration.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/help/intro.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/module.info); [ipsec/ipsec-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/ipsec-lib.pl); [ipsec/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/save.cgi); [ipsec/save_secret.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/save_secret.cgi); [ipsec/save_policy.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/save_policy.cgi); [ipsec/import.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/import.cgi); [ipsec/export.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/export.cgi); [ipsec/up.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/up.cgi); [ipsec/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ipsec/restart.cgi).

**JSONL IDs:** <code>WM.SYS.IPSEC.VIEW</code>, <code>WM.SYS.IPSEC.CONFIGURE</code>, <code>WM.SYS.IPSEC.MUTATE</code>.

<a id="module-krb5"></a>

### krb5 — Kerberos5

| Surface | Exact fields or actions |
| --- | --- |
| State fields | default realm; DNS KDC lookup policy; KDC/admin endpoints and ports; domain-to-realm mapping; logging destinations |
| View | Inspect supported Kerberos 5 client configuration values |
| Configure | Set default realm and domain mapping<br>Set KDC/admin server and DNS lookup policy<br>Set Kerberos logging destinations |

**Reference mechanism:** krb5.conf parser and limited section/field edits.

**Relations:** Kerberos-client-realm; realm-KDC; domain-realm; realm-admin-server.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Security config often protected; write/control needs separately scoped root or service authority.

**Qualification:** Client configuration module. It is not a KDC principal/keytab administration module and does not imply ticket/secret inventory.

**Evidence:** [bundled help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/krb5/help/default_realm.html); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/krb5/module.info); [krb5/krb5-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/krb5/krb5-lib.pl); [krb5/index.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/krb5/index.cgi); [krb5/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/krb5/save.cgi).

**JSONL IDs:** <code>WM.SYS.KRB5.VIEW</code>, <code>WM.SYS.KRB5.CONFIGURE</code>.

<a id="module-net"></a>

### net — Network Configuration

| Surface | Exact fields or actions |
| --- | --- |
| State fields | backend manager; interface name/ifindex/link type/MAC/MTU/status; IPv4/IPv6 addresses/prefixes; DHCP/autoconfiguration; bridge members/STP; active versus boot profile; default/static/local route; gateway/metric/device; forwarding; hostname; nameserver/search/resolution order; hosts aliases/comments |
| View | Inspect active and persistent interfaces separately<br>Inspect routes, gateways and forwarding<br>Read hostname, DNS client configuration and hosts mappings<br>Identify active configuration backend and per-record origin |
| Configure | Create, edit or delete persistent interface/address/alias or bridge definition where backend supports it<br>Set DHCP/IPv6 automatic policy, MTU, MAC and boot flag<br>Add or delete live/static/default/local route<br>Set packet forwarding<br>Change hostname, nameservers, search domains or lookup order<br>Create, edit, deactivate or delete hosts/IP-node entry |
| Mutate | Bring interface up or down<br>Save-and-apply interface definition<br>Apply supported backend configuration or reload connections<br>Add/remove active route |

**Reference mechanism:** Kernel-state command parsers plus NetworkManager keyfile/nmcli, Netplan YAML and OS-specific config adapters.

**Relations:** interface-address; interface-device; bridge-member; route-interface; resolver-profile; host-hosts-entry; config-manager.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Live link/route metadata usually readable; configuration needs CAP_NET_ADMIN, root or manager polkit authorization.

**Qualification:** Current source includes NetworkManager keyfile/nmcli, Netplan YAML, ifupdown, dhcpcd and distribution adapters. Netplan parser explicitly focuses on ethernets/bridges. Do not infer complete Wi-Fi, bond or VLAN configuration support from NetworkManager itself.

**Evidence:** [official article](https://webmin.com/docs/modules/network-configuration/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/network-configuration.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/module.info); [net/net-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/net-lib.pl); [net/net-detect.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/net-detect.pl); [net/linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/linux-lib.pl); [net/nm-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/nm-lib.pl); [net/netplan-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/netplan-lib.pl); [net/dhcpcd-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/dhcpcd-lib.pl); [net/save_aifc.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/save_aifc.cgi); [net/save_bifc.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/save_bifc.cgi); [net/save_routes.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/save_routes.cgi); [net/save_dns.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/save_dns.cgi); [net/save_host.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/save_host.cgi); [net/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/apply.cgi).

**JSONL IDs:** <code>WM.SYS.NET.VIEW</code>, <code>WM.SYS.NET.CONFIGURE</code>, <code>WM.SYS.NET.MUTATE</code>.

<a id="module-nftables"></a>

### nftables — Linux Firewall

| Surface | Exact fields or actions |
| --- | --- |
| State fields | table family/name/owner; chain base type/hook/priority/policy; ordered rule/expression/action/counter/comment; set type/flags/elements/references; source include/file; active/saved state; unmanaged table classification; service boot/running state |
| View | Inspect saved tables/chains/sets/rules and active kernel ruleset<br>Distinguish managed, external and unclaimed tables<br>Inspect named-set references and included-file origin |
| Configure | Create/import/delete table<br>Create, edit, rename or delete chain<br>Create, edit or delete typed named set<br>Add, edit, move or delete rule<br>Configure IP/CIDR allow/block, port/range, named service and DNAT/redirect forward<br>Create reviewed ruleset profile<br>Edit enumerated config files with validation |
| Mutate | Check candidate via nft -c -f<br>Apply managed tables while preserving unrelated tables<br>Revert saved rules to active snapshot<br>Clear eligible active table<br>Start/stop firewall service or set boot activation |

**Reference mechanism:** nft text parser/include handling, nft -c -f validation, scoped apply and service commands.

**Relations:** nft-table-chain-rule; rule-set-reference; rule-target-chain; table-file/include; table-owner; rule-service-port.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Runtime firewall reads and writes depend on namespace, root/CAP_NET_ADMIN and manager authorization.

**Qualification:** Actual apply path removes global flush ruleset from expanded input, rejects external-owned collisions, stages managed-table delete/recreate and validates before loading. Library GPL constraints apply to native equivalents, not Webmin BSD research.

**Evidence:** [official article](https://webmin.com/docs/modules/nftables/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nftables.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/module.info); [nftables/nftables-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/nftables-lib.pl); [nftables/save_rule.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/save_rule.cgi); [nftables/save_chain.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/save_chain.cgi); [nftables/save_set.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/save_set.cgi); [nftables/active.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/active.cgi); [nftables/import_table.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/import_table.cgi); [nftables/manage_forward.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/manage_forward.cgi); [nftables/save_manual.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/save_manual.cgi); [nftables/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/restart.cgi).

**JSONL IDs:** <code>WM.SYS.NFTABLES.VIEW</code>, <code>WM.SYS.NFTABLES.CONFIGURE</code>, <code>WM.SYS.NFTABLES.MUTATE</code>.

<a id="module-nis"></a>

### nis — NIS Client and Server

| Surface | Exact fields or actions |
| --- | --- |
| State fields | NIS domain; client server/broadcast policy; NSS order; master/slave role; map selection/source file; table records; access security; build state |
| View | Inspect NIS client, master/slave role and configured maps<br>Inspect passwd/shadow, group/gshadow, hosts, ethers, networks, netmasks, protocols, services, RPC, netgroups and aliases table contexts |
| Configure | Set NIS client/domain and NSS source policy<br>Set master/slave and map-build behavior<br>Edit supported map records and access policy |
| Mutate | Rebuild/push selected maps and apply configured NIS service changes |

**Reference mechanism:** NIS client/NSS/server/Makefile/security files, table editing and map build/apply.

**Relations:** NIS-domain-server; NIS-map-source; NIS-map-identity; client-NSS-source.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Qualification:** Boundary deeper server details belong to webmin-server-applications.md. Module manifest explicitly excludes NIS+; source file-format and OS differences matter.

**Evidence:** [official article](https://webmin.com/docs/modules/nis-client-and-server/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nis-client-and-server.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/module.info); [nis/nis-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/nis-lib.pl); [nis/debian-linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/debian-linux-lib.pl); [nis/linux-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/linux-lib.pl); [nis/index.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/index.cgi); [nis/save_client.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_client.cgi); [nis/save_server.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_server.cgi); [nis/save_security.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_security.cgi); [nis/build.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/build.cgi).

**JSONL IDs:** <code>WM.SYS.NIS.VIEW</code>, <code>WM.SYS.NIS.CONFIGURE</code>, <code>WM.SYS.NIS.MUTATE</code>.

<a id="module-pap"></a>

### pap — PPP Dialin Server

| Surface | Exact fields or actions |
| --- | --- |
| State fields | mgetty serial line/init entry; PPP local/remote IP; netmask/DNS; authentication secrets reference; allowed dialin policy; idle/options; login handler; activation state |
| View | Inspect PPP dial-in, mgetty and PAP/CHAP definitions |
| Configure | Create, edit, reorder or delete dial-in/access/secret entry<br>Set PPP address, routing/authentication and DNS options<br>Edit mgetty/login policy |
| Mutate | Apply mgetty/inittab configuration |

**Reference mechanism:** PPP/mgetty/login/secret configuration and inittab reload.

**Relations:** serial-line-dialin; dialin-PPP-profile; PPP-auth-secret-reference.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Evidence:** [official article](https://webmin.com/docs/modules/ppp-dialin-server/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ppp-dialin-server.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pap/module.info); [pap/pap-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pap/pap-lib.pl); [pap/secrets-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pap/secrets-lib.pl); [pap/save_options.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pap/save_options.cgi); [pap/save_mgetty.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pap/save_mgetty.cgi); [pap/save_dialin.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pap/save_dialin.cgi); [pap/save_secret.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pap/save_secret.cgi).

**JSONL IDs:** <code>WM.SYS.PAP.VIEW</code>, <code>WM.SYS.PAP.CONFIGURE</code>, <code>WM.SYS.PAP.MUTATE</code>.

<a id="module-ppp-client"></a>

### ppp-client — PPP Dialup Client

| Surface | Exact fields or actions |
| --- | --- |
| State fields | wvdial dialer profile; modem/device/baud; phone; account/secret reference; PID/connection details; assigned PPP interface; boot state |
| View | Inspect dialer profiles and connection status |
| Configure | Create, edit or delete wvdial dialer<br>Set modem, phone and authentication options<br>Configure startup/scheduled connection behavior |
| Mutate | Connect or disconnect dialer<br>Initialize modem configuration through supported setup action |

**Reference mechanism:** wvdial config, connect/disconnect process control and optional wvdialconf initialization.

**Relations:** dialer-modem; dialer-PPP-session; PPP-session-interface.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Evidence:** [official article](https://webmin.com/docs/modules/ppp-dialup-client/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ppp-dialup-client.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ppp-client/module.info); [ppp-client/ppp-client-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ppp-client/ppp-client-lib.pl); [ppp-client/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ppp-client/save.cgi); [ppp-client/connect.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ppp-client/connect.cgi); [ppp-client/disconnect.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ppp-client/disconnect.cgi); [ppp-client/bootup.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ppp-client/bootup.cgi).

**JSONL IDs:** <code>WM.SYS.PPP_CLIENT.VIEW</code>, <code>WM.SYS.PPP_CLIENT.CONFIGURE</code>, <code>WM.SYS.PPP_CLIENT.MUTATE</code>.

<a id="module-pptp-client"></a>

### pptp-client — PPTP VPN Client

| Surface | Exact fields or actions |
| --- | --- |
| State fields | tunnel/peer name; server address; user/secret reference; MPPE/PPP options; route network/gateway; PPP interface/PID; connected/boot state |
| View | Inspect PPTP tunnels, connected interfaces and routes |
| Configure | Create, edit or delete tunnel profile<br>Set PPP/MPPE authentication options and tunnel routes<br>Set boot activation |
| Mutate | Connect or disconnect selected PPTP tunnel |

**Reference mechanism:** PPP peer/CHAP/options files, pptp/pppd and route commands.

**Relations:** PPTP-profile-peer; tunnel-PPP-interface; tunnel-route.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Qualification:** Legacy protocol inventory/migration only. Do not recommend PPTP as secure VPN design.

**Evidence:** [official article](https://webmin.com/docs/modules/pptp-vpn-client/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/pptp-vpn-client.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-client/module.info); [pptp-client/pptp-client-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-client/pptp-client-lib.pl); [pptp-client/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-client/save.cgi); [pptp-client/save_opts.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-client/save_opts.cgi); [pptp-client/conn.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-client/conn.cgi); [pptp-client/disc.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-client/disc.cgi).

**JSONL IDs:** <code>WM.SYS.PPTP_CLIENT.VIEW</code>, <code>WM.SYS.PPTP_CLIENT.CONFIGURE</code>, <code>WM.SYS.PPTP_CLIENT.MUTATE</code>.

<a id="module-pptp-server"></a>

### pptp-server — PPTP VPN Server

| Surface | Exact fields or actions |
| --- | --- |
| State fields | listen address; local/remote address pools; PPP options; account/secret references; connected users/PIDs/interfaces; daemon version/state |
| View | Inspect legacy PPTP server config and current client connections |
| Configure | Set listen/address pool/PPP/MPPE policy<br>Create, edit or delete client secret/access record |
| Mutate | Disconnect selected client<br>Apply, start or stop daemon |

**Reference mechanism:** pptpd/PPP/CHAP config, process connection parsing and daemon control.

**Relations:** PPTP-server-client; client-PPP-interface; address-pool-allocation.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Qualification:** Boundary application detail belongs to webmin-server-applications.md. Reference support is not endorsement of PPTP security.

**Evidence:** [official article](https://webmin.com/docs/modules/pptp-vpn-server/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/pptp-vpn-server.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/module.info); [pptp-server/pptp-server-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/pptp-server-lib.pl); [pptp-server/save_conf.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/save_conf.cgi); [pptp-server/save_options.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/save_options.cgi); [pptp-server/save_secret.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/save_secret.cgi); [pptp-server/list_conns.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/list_conns.cgi); [pptp-server/disc.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/disc.cgi); [pptp-server/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/apply.cgi).

**JSONL IDs:** <code>WM.SYS.PPTP_SERVER.VIEW</code>, <code>WM.SYS.PPTP_SERVER.CONFIGURE</code>, <code>WM.SYS.PPTP_SERVER.MUTATE</code>.

<a id="module-sgiexports"></a>

### sgiexports — NFS Exports

| Surface | Exact fields or actions |
| --- | --- |
| State fields | IRIX exported path; host/client option set; active/comment state; source line |
| View | Inspect IRIX NFS export definitions |
| Configure | Create, modify, deactivate or delete export and options |
| Mutate | Unexport/re-export configured definitions through apply command |

**Reference mechanism:** IRIX exports parser and exportfs unexport/re-export.

**Relations:** IRIX-export-filesystem; export-client-policy.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Evidence:** [official article](https://webmin.com/docs/modules/nfs-exports/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nfs-exports.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sgiexports/module.info); [sgiexports/sgiexports-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sgiexports/sgiexports-lib.pl); [sgiexports/save_export.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sgiexports/save_export.cgi); [sgiexports/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sgiexports/apply.cgi).

**JSONL IDs:** <code>WM.SYS.SGIEXPORTS.VIEW</code>, <code>WM.SYS.SGIEXPORTS.CONFIGURE</code>, <code>WM.SYS.SGIEXPORTS.MUTATE</code>.

<a id="module-shorewall"></a>

### shorewall — Shorewall Firewall

| Surface | Exact fields or actions |
| --- | --- |
| State fields | zones/interfaces/hosts; policy/rules; NAT/masquerade; TOS; proxy ARP; stopped routes; tunnels; blacklist; providers/route rules; parameters/global configuration; daemon version/status |
| View | Inspect supported Shorewall IPv4 tables and firewall status/dump |
| Configure | Create, edit, reorder or delete supported table rows/comments<br>Edit supported global parameters and raw configuration |
| Mutate | Check, start, stop, restart, refresh, clear or change interface up/down state through Shorewall commands |

**Reference mechanism:** Supported Shorewall table parsers, manual files and shorewall lifecycle/check commands.

**Relations:** Shorewall-zone-interface; zone-policy; rule-service; provider-route.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Runtime firewall reads and writes depend on namespace, root/CAP_NET_ADMIN and manager authorization.

**Qualification:** Current source exposes a subset of Shorewall configuration tables and optional before/after command hooks. No separate current article/help directory found.

**Evidence:** [official manifest description; no dedicated guide in inspected set](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall/module.info); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall/module.info); [shorewall/shorewall-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall/shorewall-lib.pl); [shorewall/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall/save.cgi); [shorewall/check.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall/check.cgi); [shorewall/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall/restart.cgi); [shorewall/refresh.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall/refresh.cgi); [shorewall/status.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall/status.cgi).

**JSONL IDs:** <code>WM.SYS.SHOREWALL.VIEW</code>, <code>WM.SYS.SHOREWALL.CONFIGURE</code>, <code>WM.SYS.SHOREWALL.MUTATE</code>.

<a id="module-shorewall6"></a>

### shorewall6 — Shorewall6 Firewall

| Surface | Exact fields or actions |
| --- | --- |
| State fields | IPv6 zones/interfaces/hosts; policy/rules/TOS; proxy NDP; routestopped; tunnels; blacklist; providers; params/global config; status/version |
| View | Inspect supported Shorewall6 tables, status and dump |
| Configure | Create, edit, reorder or delete supported IPv6 table rows/comments<br>Edit supported global parameters/raw config |
| Mutate | Check, start, stop, restart, refresh, clear or change interface up/down state through Shorewall6 commands |

**Reference mechanism:** Supported Shorewall6 table parsers, manual files and shorewall6 lifecycle/check commands.

**Relations:** Shorewall6-zone-interface; rule-IPv6-selector; proxy-NDP.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Runtime firewall reads and writes depend on namespace, root/CAP_NET_ADMIN and manager authorization.

**Qualification:** Separate IPv6 module. IPv4 NAT table capability is not blindly carried across.

**Evidence:** [official manifest description; no dedicated guide in inspected set](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall6/module.info); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall6/module.info); [shorewall6/shorewall6-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall6/shorewall6-lib.pl); [shorewall6/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall6/save.cgi); [shorewall6/check.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall6/check.cgi); [shorewall6/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall6/restart.cgi); [shorewall6/status.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shorewall6/status.cgi).

**JSONL IDs:** <code>WM.SYS.SHOREWALL6.VIEW</code>, <code>WM.SYS.SHOREWALL6.CONFIGURE</code>, <code>WM.SYS.SHOREWALL6.MUTATE</code>.

<a id="module-stunnel"></a>

### stunnel — SSL Tunnels

| Surface | Exact fields or actions |
| --- | --- |
| State fields | tunnel name; accept bind/port; client/server mode; remote connect endpoint or exec/pty; certificate path; tcp-wrapper service; active flag; inetd/xinetd/standalone origin |
| View | Inspect configured TLS tunnel endpoints, modes and certificate references |
| Configure | Create, edit, enable/disable or delete tunnel<br>Set local/remote address, certificate path and execution or proxy mode |
| Mutate | Apply standalone or inetd/xinetd integration changes |

**Reference mechanism:** stunnel config and inetd/xinetd or standalone tunnel definitions and apply.

**Relations:** TLS-tunnel-listener; tunnel-upstream; tunnel-certificate-reference; tunnel-launch-provider.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Qualification:** Boundary application details belong to webmin-server-applications.md. Exec/pty tunnel mode grants command authority and is not a recommended Broker primitive.

**Evidence:** [official article](https://webmin.com/docs/modules/ssl-tunnels/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ssl-tunnels.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/module.info); [stunnel/stunnel-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/stunnel-lib.pl); [stunnel/save_stunnel.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/save_stunnel.cgi); [stunnel/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/apply.cgi).

**JSONL IDs:** <code>WM.SYS.STUNNEL.VIEW</code>, <code>WM.SYS.STUNNEL.CONFIGURE</code>, <code>WM.SYS.STUNNEL.MUTATE</code>.

<a id="module-tcpwrappers"></a>

### tcpwrappers — TCP Wrappers

| Surface | Exact fields or actions |
| --- | --- |
| State fields | allow/deny file; service selector and exceptions; host/network/netgroup selector and exceptions; optional action directives/commands; rule source ID |
| View | Inspect hosts.allow and hosts.deny rules and selected services |
| Configure | Create, edit or delete service/host access rule<br>Set supported optional rule directives/commands (reference only) |

**Reference mechanism:** hosts.allow/hosts.deny parser and edits; optional wrapper command directives.

**Relations:** tcpwrapper-rule-service; rule-client-selector.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Qualification:** Only wrapper-aware programs honor these files. Do not present these rules as a host firewall or modern OpenSSH enforcement guarantee.

**Evidence:** [official article](https://webmin.com/docs/modules/tcp-wrappers/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/tcp-wrappers.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tcpwrappers/module.info); [tcpwrappers/tcpwrappers-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tcpwrappers/tcpwrappers-lib.pl); [tcpwrappers/save_rule.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tcpwrappers/save_rule.cgi); [tcpwrappers/delete_rules.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tcpwrappers/delete_rules.cgi).

**JSONL IDs:** <code>WM.SYS.TCPWRAPPERS.VIEW</code>, <code>WM.SYS.TCPWRAPPERS.CONFIGURE</code>.

<a id="module-xinetd"></a>

### xinetd — Network Services

| Surface | Exact fields or actions |
| --- | --- |
| State fields | service ID; included file; disable flag; bind/port/protocol/socket; executable/args or redirect endpoint; user/group; instance/rate limits; allowed/denied clients; access times/logging; global defaults |
| View | Inspect xinetd services, inherited defaults and configuration origin |
| Configure | Create, edit or delete service<br>Bulk enable/disable services<br>Set executable or redirect, identity, network ACL, time/rate/instance and logging policy<br>Set global defaults |
| Mutate | Start or reload/restart xinetd |

**Reference mechanism:** xinetd block/include parser, defaults/service edits and daemon lifecycle.

**Relations:** xinetd-service-defaults; service-endpoint; service-identity; service-exec/redirect.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference generally writes protected configuration as root; delegated read access may be possible.

**Evidence:** [official article](https://webmin.com/docs/modules/network-services/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/network-services.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xinetd/module.info); [xinetd/xinetd-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xinetd/xinetd-lib.pl); [xinetd/save_serv.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xinetd/save_serv.cgi); [xinetd/save_defaults.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xinetd/save_defaults.cgi); [xinetd/mass_enable.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xinetd/mass_enable.cgi); [xinetd/restart.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xinetd/restart.cgi).

**JSONL IDs:** <code>WM.SYS.XINETD.VIEW</code>, <code>WM.SYS.XINETD.CONFIGURE</code>, <code>WM.SYS.XINETD.MUTATE</code>.

## Cluster details — 9 modules

<a id="module-cluster-copy"></a>

### cluster-copy — Cluster Copy Files

| Surface | Exact fields or actions |
| --- | --- |
| State fields | job ID; source files/directories; destination mode/path; frozen host/group selector; schedule; pre/post command location; per-host copied files/directories/errors; ownership/mode |
| View | Inspect file-distribution jobs, target selectors and per-host copy results |
| Observe | Run scheduled copies and retain per-run reports |
| Configure | Create, edit or delete copy job<br>Set source/destination mapping, selected hosts/groups and schedule<br>Select local/remote pre/post hook (reference only) |
| Mutate | Copy selected files/directories now<br>Create remote directories and preserve UID/GID/mode<br>Run configured pre/post command (reference only) |

**Reference mechanism:** Webmin fast RPC remote_write/remote_eval, one fork per selected host and size-only post-copy check.

**Relations:** copy-job-target-set; copy-job-source; copy-result-target-file; transfer-artifact-generation.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference Webmin RPC uses configured remote Webmin credentials. Proposed fanout must delegate per-target capability, not root credentials.

**Qualification:** Requires fast RPC mode. Source verifies file size after remote_write, not cryptographic identity. Forks per host and reads serialized results in target order; no distributed transaction is implied.

**Evidence:** [official article](https://webmin.com/docs/modules/cluster-copy-files/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/cluster-copy-files.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-copy/module.info); [cluster-copy/cluster-copy-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-copy/cluster-copy-lib.pl); [cluster-copy/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-copy/save.cgi); [cluster-copy/copy.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-copy/copy.pl); [cluster-copy/exec.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-copy/exec.cgi).

**JSONL IDs:** <code>WM.SYS.CLUSTER_COPY.VIEW</code>, <code>WM.SYS.CLUSTER_COPY.OBSERVE</code>, <code>WM.SYS.CLUSTER_COPY.CONFIGURE</code>, <code>WM.SYS.CLUSTER_COPY.MUTATE</code>.

<a id="module-cluster-cron"></a>

### cluster-cron — Cluster Cron Jobs

| Surface | Exact fields or actions |
| --- | --- |
| State fields | cluster job ID; central cron schedule; command/input/account; selected hosts/groups; per-host output/error; local wrapper file |
| View | Inspect central scheduled fanout job, principal and target selectors |
| Observe | Trigger fanout on central cron schedule |
| Configure | Create, edit, deactivate or delete central cluster cron job<br>Set run account, command/input, schedule and targets |
| Mutate | Run selected fanout job now<br>Transfer stdin to each target and execute remote command as selected account (reference only) |

**Reference mechanism:** Central cron wrapper, Webmin remote_write/remote_eval as selected account, per-host fork and buffered results.

**Relations:** central-schedule-fanout; fanout-child-target; child-principal; child-output.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference Webmin RPC uses configured remote Webmin credentials. Proposed fanout must delegate per-target capability, not root credentials.

**Qualification:** Not cron synchronization onto every target. Central cron invokes remote work. Source deduplicates host IDs, forks per host, captures output and removes remote input tempfiles.

**Evidence:** [official article](https://webmin.com/docs/modules/cluster-cron-jobs/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/cluster-cron-jobs.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-cron/module.info); [cluster-cron/cluster-cron-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-cron/cluster-cron-lib.pl); [cluster-cron/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-cron/save.cgi); [cluster-cron/cron.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-cron/cron.pl); [cluster-cron/exec.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-cron/exec.cgi).

**JSONL IDs:** <code>WM.SYS.CLUSTER_CRON.VIEW</code>, <code>WM.SYS.CLUSTER_CRON.OBSERVE</code>, <code>WM.SYS.CLUSTER_CRON.CONFIGURE</code>, <code>WM.SYS.CLUSTER_CRON.MUTATE</code>.

<a id="module-cluster-passwd"></a>

### cluster-passwd — Cluster Change Passwords

| Surface | Exact fields or actions |
| --- | --- |
| State fields | logical username; existing target accounts; per-target provider/hash format; authorization; per-target success/failure; optional application-sync policy |
| View | Find hosts on which selected account exists and caller may change password |
| Configure | Select eligible targets and optional other-module password synchronization |
| Mutate | Change password on each eligible host using that target password provider |

**Reference mechanism:** Per-target RPC encrypt_password/modify_user and optional before/after/application synchronization.

**Relations:** password-change-logical-account; password-child-target-principal.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference Webmin RPC uses configured remote Webmin credentials. Proposed fanout must delegate per-target capability, not root credentials.

**Qualification:** Source iterates targets, refreshes existence and encrypts remotely, but passes plaintext to remote provider/hooks. Proposed secret channels must exclude plaintext from persisted operation payloads and audit output.

**Evidence:** [official article](https://webmin.com/docs/modules/cluster-change-passwords/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/cluster-change-passwords.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-passwd/module.info); [cluster-passwd/cluster-passwd-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-passwd/cluster-passwd-lib.pl); [cluster-passwd/save_passwd.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-passwd/save_passwd.cgi).

**JSONL IDs:** <code>WM.SYS.CLUSTER_PASSWD.VIEW</code>, <code>WM.SYS.CLUSTER_PASSWD.CONFIGURE</code>, <code>WM.SYS.CLUSTER_PASSWD.MUTATE</code>.

<a id="module-cluster-shell"></a>

### cluster-shell — Cluster Shell Commands

| Surface | Exact fields or actions |
| --- | --- |
| State fields | command/history; selected host/group/local/all selector; per-target contact result; buffered combined stdout/stderr; target identity |
| View | Inspect command history and per-target command results |
| Configure | Choose selected hosts/groups or local host<br>Clear stored command history |
| Mutate | Execute arbitrary shell command on selected Webmin servers concurrently (reference only; explicitly not a proposed Broker API) |

**Reference mechanism:** Webmin remote_eval arbitrary shell in per-host forks and persisted command history.

**Relations:** fanout-operation-target; target-command-result.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference Webmin RPC uses configured remote Webmin credentials. Proposed fanout must delegate per-target capability, not root credentials.

**Qualification:** This module demonstrates unsafe authority shape to avoid. Adopt bounded typed action fanout and per-target receipts, never remote_eval shell.

**Evidence:** [official article](https://webmin.com/docs/modules/cluster-shell-commands/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/cluster-shell-commands.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-shell/module.info); [cluster-shell/cluster-shell-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-shell/cluster-shell-lib.pl); [cluster-shell/index.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-shell/index.cgi); [cluster-shell/run.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-shell/run.cgi).

**JSONL IDs:** <code>WM.SYS.CLUSTER_SHELL.VIEW</code>, <code>WM.SYS.CLUSTER_SHELL.CONFIGURE</code>, <code>WM.SYS.CLUSTER_SHELL.MUTATE</code>.

<a id="module-cluster-software"></a>

### cluster-software — Cluster Software Packages

| Surface | Exact fields or actions |
| --- | --- |
| State fields | managed target/OS/package system; cached installed package/version/class; cache freshness; package presence by target; comparison differences; source artifact/download mode; install/remove options; per-target result |
| View | Search cached packages across targets<br>Inspect target-specific package files<br>Compare installed sets/versions<br>Inspect managed target package-system compatibility |
| Observe | Refresh target package lists with per-target additions/removals/errors |
| Configure | Add/remove managed target or group<br>Select all, selected, group or missing-package targets<br>Set package transfer/shared-path/per-host download behavior<br>Choose supported install/remove options and serial mode |
| Mutate | Install or remove packages on selected compatible targets<br>Transfer package once or let each target download explicitly |

**Reference mechanism:** Cached remote package inventories, compatibility checks, RPC package operations and bounded/serial install paths.

**Relations:** target-package-inventory; package-version-target; fleet-package-plan; artifact-transfer-target.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference Webmin RPC uses configured remote Webmin credentials. Proposed fanout must delegate per-target capability, not root credentials.

**Qualification:** Same package-system restriction is explicit; source defines parallel_max=20 for package handling and also ships serial install path. Cached data can drift after out-of-band changes.

**Evidence:** [official article](https://webmin.com/docs/modules/cluster-software-packages/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/cluster-software-packages.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/module.info); [cluster-software/cluster-software-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/cluster-software-lib.pl); [cluster-software/refresh.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/refresh.cgi); [cluster-software/compare.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/compare.cgi); [cluster-software/do_install.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/do_install.cgi); [cluster-software/do_install_serial.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/do_install_serial.cgi); [cluster-software/delete_packs.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/delete_packs.cgi).

**JSONL IDs:** <code>WM.SYS.CLUSTER_SOFTWARE.VIEW</code>, <code>WM.SYS.CLUSTER_SOFTWARE.OBSERVE</code>, <code>WM.SYS.CLUSTER_SOFTWARE.CONFIGURE</code>, <code>WM.SYS.CLUSTER_SOFTWARE.MUTATE</code>.

<a id="module-cluster-useradmin"></a>

### cluster-useradmin — Cluster Users and Groups

| Surface | Exact fields or actions |
| --- | --- |
| State fields | managed target/OS/account-file format; cached user/group records; UID/GID availability across hosts; per-field set/no-change; membership add/remove; shared-home operation mode; proposed synchronization; per-target outcome |
| View | Search users/groups across targets and compare presence<br>Inspect account-file compatibility and cached inventory freshness<br>Preview missing-account synchronization |
| Observe | Refresh per-target user/group cache and report differences |
| Configure | Add/remove managed target<br>Choose per-field set/no-change and membership add/remove<br>Select one/all hosts for shared-home operations<br>Select synchronization user/group/UID range filters |
| Mutate | Create, modify or delete accounts/groups on selected hosts<br>Create missing users/groups via previewed synchronization<br>Create/move/delete home or change file ownership explicitly<br>Invoke application synchronization hooks (reference only) |

**Reference mechanism:** Cached remote identities, shared-format checks and per-target RPC account/file side effects.

**Relations:** logical-account-target-principal; fleet-UID/GID-allocation; shared-home-filesystem; identity-sync-plan-target.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference Webmin RPC uses configured remote Webmin credentials. Proposed fanout must delegate per-target capability, not root credentials.

**Qualification:** Synchronization creates missing records; it does not reconcile all fields or delete extras. Failures on one host do not roll back successful others. Avoid synchronizing all system accounts across different OSes.

**Evidence:** [official article](https://webmin.com/docs/modules/cluster-users-and-groups/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/cluster-users-and-groups.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/module.info); [cluster-useradmin/cluster-useradmin-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/cluster-useradmin-lib.pl); [cluster-useradmin/add.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/add.cgi); [cluster-useradmin/refresh.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/refresh.cgi); [cluster-useradmin/create_user.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/create_user.cgi); [cluster-useradmin/save_user.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/save_user.cgi); [cluster-useradmin/delete_user.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/delete_user.cgi); [cluster-useradmin/save_group.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/save_group.cgi); [cluster-useradmin/sync.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/sync.cgi).

**JSONL IDs:** <code>WM.SYS.CLUSTER_USERADMIN.VIEW</code>, <code>WM.SYS.CLUSTER_USERADMIN.OBSERVE</code>, <code>WM.SYS.CLUSTER_USERADMIN.CONFIGURE</code>, <code>WM.SYS.CLUSTER_USERADMIN.MUTATE</code>.

<a id="module-cluster-usermin"></a>

### cluster-usermin — Cluster Usermin Servers

| Surface | Exact fields or actions |
| --- | --- |
| State fields | Usermin target/version; modules/themes; users/groups/access policy; cached inventory; rollout/synchronization selection; per-target result |
| View | Inventory remote Usermin modules, themes and access policy |
| Observe | Refresh remote Usermin administration inventory |
| Configure | Set selected remote Usermin module access controls<br>Select synchronization and rollout targets |
| Mutate | Install/update/delete modules or themes<br>Upgrade Usermin<br>Synchronize selected module/access configuration |

**Reference mechanism:** Webmin/Usermin RPC module/theme/ACL inventory, changes and upgrades.

**Relations:** Usermin-instance-target; Usermin-module-ACL; rollout-child-target.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference Webmin RPC uses configured remote Webmin credentials. Proposed fanout must delegate per-target capability, not root credentials.

**Evidence:** [official article](https://webmin.com/docs/modules/cluster-usermin-servers/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/cluster-usermin-servers.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-usermin/module.info); [cluster-usermin/cluster-usermin-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-usermin/cluster-usermin-lib.pl); [cluster-usermin/install.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-usermin/install.cgi); [cluster-usermin/upgrade.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-usermin/upgrade.cgi); [cluster-usermin/save_acl.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-usermin/save_acl.cgi); [cluster-usermin/sync.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-usermin/sync.cgi).

**JSONL IDs:** <code>WM.SYS.CLUSTER_USERMIN.VIEW</code>, <code>WM.SYS.CLUSTER_USERMIN.OBSERVE</code>, <code>WM.SYS.CLUSTER_USERMIN.CONFIGURE</code>, <code>WM.SYS.CLUSTER_USERMIN.MUTATE</code>.

<a id="module-cluster-webmin"></a>

### cluster-webmin — Cluster Webmin Servers

| Surface | Exact fields or actions |
| --- | --- |
| State fields | Webmin target/version; installed modules/themes; Webmin users/groups; module ACL; module/global configuration; cached inventory; synchronization selection; per-target result |
| View | Inventory Webmin versions, modules, themes, users, groups and ACLs across targets |
| Observe | Refresh cached remote Webmin administration inventory |
| Configure | Create, edit or delete Webmin users/groups and ACLs on selected targets<br>Set selected module/config values<br>Preview/select synchronization |
| Mutate | Install/update/delete module or theme on selected targets<br>Upgrade Webmin installation<br>Synchronize selected Webmin users/groups/modules/configuration where offered |

**Reference mechanism:** Webmin RPC module/theme/user/group/config inventory, changes and upgrades.

**Relations:** agent-version-target; plugin-target; controller-identity-ACL; remote-admin-config.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference Webmin RPC uses configured remote Webmin credentials. Proposed fanout must delegate per-target capability, not root credentials.

**Qualification:** Product-specific Webmin administration is not a Broker plugin manager contract. Useful pattern: version/capability inventory, explicit rollout and target-scoped auth. Deeper Webmin auth detail is cross-referenced.

**Evidence:** [official article](https://webmin.com/docs/modules/cluster-webmin-servers/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/cluster-webmin-servers.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/module.info); [cluster-webmin/cluster-webmin-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/cluster-webmin-lib.pl); [cluster-webmin/install.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/install.cgi); [cluster-webmin/upgrade.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/upgrade.cgi); [cluster-webmin/save_user.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/save_user.cgi); [cluster-webmin/save_group.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/save_group.cgi); [cluster-webmin/save_acl.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/save_acl.cgi); [cluster-webmin/save_config.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/save_config.cgi); [cluster-webmin/sync.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-webmin/sync.cgi).

**JSONL IDs:** <code>WM.SYS.CLUSTER_WEBMIN.VIEW</code>, <code>WM.SYS.CLUSTER_WEBMIN.OBSERVE</code>, <code>WM.SYS.CLUSTER_WEBMIN.CONFIGURE</code>, <code>WM.SYS.CLUSTER_WEBMIN.MUTATE</code>.

<a id="module-heartbeat"></a>

### heartbeat — Heartbeat Monitor

| Surface | Exact fields or actions |
| --- | --- |
| State fields | cluster nodes; heartbeat transport/interfaces; keepalive/deadtime; resource group/owner; resource command; failback/options; authentication key reference; daemon status |
| View | Inspect legacy Heartbeat node/resource topology, configuration and runtime status |
| Configure | Set nodes, communication and timing/failover policy<br>Create, edit or delete resource grouping/owner<br>Configure authentication key references |
| Mutate | Start Heartbeat<br>Apply/reload configured Heartbeat resources |

**Reference mechanism:** Heartbeat ha.cf/haresources/authkeys parsers and heartbeat -s/start/reload commands.

**Relations:** HA-cluster-node; resource-group-preferred-node; resource-agent-service; heartbeat-transport.

**Priority:** P2 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Reference Webmin RPC uses configured remote Webmin credentials. Proposed fanout must delegate per-target capability, not root credentials.

**Qualification:** Legacy Heartbeat module does not establish Pacemaker/Corosync management, quorum guarantees, fencing or split-brain-safe remediation. Never infer these from cluster UI.

**Evidence:** [official manifest description; no dedicated guide in inspected set](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/module.info); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/module.info); [heartbeat/heartbeat-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/heartbeat-lib.pl); [heartbeat/index.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/index.cgi); [heartbeat/save_conf.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/save_conf.cgi); [heartbeat/save_node.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/save_node.cgi); [heartbeat/save_auth.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/save_auth.cgi); [heartbeat/edit_res.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/edit_res.cgi); [heartbeat/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/apply.cgi); [heartbeat/start.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/heartbeat/start.cgi).

**JSONL IDs:** <code>WM.SYS.HEARTBEAT.VIEW</code>, <code>WM.SYS.HEARTBEAT.CONFIGURE</code>, <code>WM.SYS.HEARTBEAT.MUTATE</code>.

## Associated contexts details — 5 modules

<a id="module-backup-config"></a>

### backup-config — Backup Configuration Files

| Surface | Exact fields or actions |
| --- | --- |
| State fields | backup definition; selected modules; module-declared config paths; extra paths; destination/credential reference; cron schedule; archive module manifests; restore selection/apply policy |
| View | Inspect module-scoped configuration backup plans and archive manifests |
| Observe | Run scheduled configuration backup and status reporting |
| Configure | Create, edit or delete backup job<br>Choose modules/files, destination and schedule |
| Mutate | Back up selected configuration now<br>Restore selected module files from explicit archive<br>Optionally invoke per-module apply hooks after restore |

**Reference mechanism:** Per-module declared config manifests, tar/gzip/SCP/FTP and optional restore apply hooks.

**Relations:** module-config-manifest; backup-artifact-module; restore-file-apply-hook.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Basic topology often readable; raw health and destructive storage operations require root, device access or polkit.

**Qualification:** Associated Webmin-category context. Restore is privileged file replacement, not a complete system image or arbitrary safe rollback; deeper product detail in companion catalogue.

**Evidence:** [official article](https://webmin.com/docs/modules/backup-configuration-files/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/backup-configuration-files.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/module.info); [backup-config/backup-config-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/backup-config-lib.pl); [backup-config/backup.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/backup.pl); [backup-config/save.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/save.cgi); [backup-config/restore.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/restore.cgi).

**JSONL IDs:** <code>WM.SYS.BACKUP_CONFIG.VIEW</code>, <code>WM.SYS.BACKUP_CONFIG.OBSERVE</code>, <code>WM.SYS.BACKUP_CONFIG.CONFIGURE</code>, <code>WM.SYS.BACKUP_CONFIG.MUTATE</code>.

<a id="module-servers"></a>

### servers — Webmin Servers Index

| Surface | Exact fields or actions |
| --- | --- |
| State fields | target ID; host/port/TLS; description/OS type; group membership; RPC mode; credential reference (never exported secret); access restriction; last discovery/contact context |
| View | List registered Webmin targets and groups<br>Inspect selected target connection/RPC characteristics |
| Observe | Run explicitly configured scheduled discovery |
| Configure | Register, edit or remove target<br>Group targets and set target access policy<br>Select configured credential mode |
| Mutate | Discover explicitly scoped remote Webmin targets<br>Open remote management link (presentation only) |

**Reference mechanism:** Target registry files and Webmin RPC login/discovery modes.

**Relations:** target-group; target-endpoint; target-credential-reference; target-capability.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Apply least privilege per source and action; agent registration never grants OS root implicitly.

**Qualification:** Webmin-category associated context, deeper detail in companion catalogue. Proposal uses stable enrollment/agent identity, not hostname as authority or copied root password.

**Evidence:** [official article](https://webmin.com/docs/modules/webmin-servers-index/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/webmin-servers-index.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/module.info); [servers/servers-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/servers-lib.pl); [servers/save_serv.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/save_serv.cgi); [servers/find.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/find.cgi); [servers/auto.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/auto.pl).

**JSONL IDs:** <code>WM.SYS.SERVERS.VIEW</code>, <code>WM.SYS.SERVERS.OBSERVE</code>, <code>WM.SYS.SERVERS.CONFIGURE</code>, <code>WM.SYS.SERVERS.MUTATE</code>.

<a id="module-sshd"></a>

### sshd — SSH Server

| Surface | Exact fields or actions |
| --- | --- |
| State fields | daemon/provider/version; listen address/port/protocol; authentication/root-login policy; allowed/denied users/groups; forwarding/X11 policy; host key/public identity reference; authorized key setup policy; SSH client host options; socket-activation unit |
| View | Inspect host SSH access and authentication policy<br>Inspect listener/service/socket linkage and public key setup context<br>Inspect system client Host options |
| Configure | Set authentication/root-login and access restrictions<br>Set listening/forwarding/logging options<br>Set authorized public-key setup behavior and per-host client options |
| Mutate | Apply SSH config via configured service restart or HUP; handle socket unit when present<br>Start or stop SSH service (reference; main daemon detail is in companion catalogue) |

**Reference mechanism:** SSH config/client-host parser and locked writes, key setup helpers, socket-aware restart or HUP.

**Relations:** SSH-listener-service; SSH-policy-user/group; SSH-host-key-reference; SSH-service-socket-unit; login-session.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Security config often protected; write/control needs separately scoped root or service authority.

**Qualification:** Supplemental Servers-category module because SSH/security was explicitly requested. Deep daemon detail belongs to webmin-server-applications.md. Native OpenSSH has no general administration D-Bus API; bounded sshd -t/-T validation is a deliberate command-backed provider option, not native inventory.

**Evidence:** [official article](https://webmin.com/docs/modules/ssh-server/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ssh-server.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/module.info); [sshd/sshd-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/sshd-lib.pl); [sshd/save_access.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_access.cgi); [sshd/save_users.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_users.cgi); [sshd/save_net.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_net.cgi); [sshd/edit_keys.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/edit_keys.cgi); [sshd/save_sync.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_sync.cgi); [sshd/apply.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/apply.cgi).

**JSONL IDs:** <code>WM.SYS.SSHD.VIEW</code>, <code>WM.SYS.SSHD.CONFIGURE</code>, <code>WM.SYS.SSHD.MUTATE</code>.

<a id="module-status"></a>

### status — System and Server Status

| Surface | Exact fields or actions |
| --- | --- |
| State fields | monitor ID/type/config; execution host/group; probed endpoint; up/down/not-installed/timeout/Webmin-error; last check/history; threshold; schedule; transition policy; command execution host; notification destination |
| View | Inspect local or remote health checks and per-host results<br>Inspect resource thresholds, dependencies and recent history<br>Separate monitoring-agent reachability from service health |
| Observe | Schedule checks with hour/day constraints and transition notifications<br>Probe explicit TCP/HTTP/DNS/ping/TLS certificate or local resource/service target<br>Track failure/recovery per execution host |
| Configure | Create, edit or delete monitor/template<br>Set thresholds, schedules and reporting<br>Select check host/group separately from command execution host<br>Configure up/down/timeout commands (reference only) |
| Mutate | Refresh selected checks now<br>Run configured transition commands locally or on check host (reference only; replace with approved typed remediation) |

**Reference mechanism:** Type-specific monitor handlers, remote Webmin RPC, timeout alarms, cron/history/notifications and transition commands.

**Relations:** monitor-check-execution-host; monitor-probed-endpoint; health-result-target; incident-remediation-policy; notification-destination.

**Priority:** P0 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Apply least privilege per source and action; agent registration never grants OS root implicitly.

**Qualification:** Tools-category associated context, deeper UI/monitor implementation in companion catalogue. service_status gives each host an up to 60-second alarm and distinguishes -1 unsupported/not installed, -2 RPC/Webmin error, -3 timeout. No arbitrary command policy is recommended.

**Evidence:** [official article](https://webmin.com/docs/modules/system-and-server-status/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/system-and-server-status.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/module.info); [status/status-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/status-lib.pl); [status/monitor.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/monitor.pl); [status/save_mon.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/save_mon.cgi); [status/save_sched.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/save_sched.cgi); [status/status_monitor_api.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/status_monitor_api.pl); [status/proc-monitor.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/proc-monitor.pl); [status/init-monitor.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/init-monitor.pl); [status/tcp-monitor.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/tcp-monitor.pl); [status/http-monitor.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/http-monitor.pl); [status/dns-monitor.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/dns-monitor.pl); [status/sslcert-monitor.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/sslcert-monitor.pl).

**JSONL IDs:** <code>WM.SYS.STATUS.VIEW</code>, <code>WM.SYS.STATUS.OBSERVE</code>, <code>WM.SYS.STATUS.CONFIGURE</code>, <code>WM.SYS.STATUS.MUTATE</code>.

<a id="module-webminlog"></a>

### webminlog — Webmin Actions Log

| Surface | Exact fields or actions |
| --- | --- |
| State fields | action ID/time; actor; client IP; module/action/object; annotations; recorded command output; changed-file before image/diff/type; allowed rollback files |
| View | Search Webmin administration actions by actor/module/time/IP<br>Inspect action details, output, changed files and diffs |
| Configure | Annotate action<br>Configure permitted log access and notifications |
| Mutate | Restore selected recorded file/link before-images after confirmation and ACL checks |

**Reference mechanism:** Webmin action-log parser, diffs/outputs/before-images and selected file/link rollback.

**Relations:** audit-action-actor; audit-action-resource; action-file-diff; rollback-source-action.

**Priority:** P1 for the most useful observation surface; privileged and destructive write rows can have lower implementation priority. **Privilege:** Read only authorized logs. Changing daemon configuration, ownership or rotation policy normally requires root.

**Qualification:** This is Webmin action history, not Linux auditd, immutable OS security audit or universal transactional rollback. Rollback CGI replaces recorded files/links; it does not undo package scripts, data deletion or runtime state.

**Evidence:** [official article](https://webmin.com/docs/modules/webmin-actions-log/); [pinned article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/webmin-actions-log.md); [manifest](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/module.info); [webminlog/webminlog-lib.pl](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/webminlog-lib.pl); [webminlog/search.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/search.cgi); [webminlog/view.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/view.cgi); [webminlog/rollback.cgi](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/rollback.cgi).

**JSONL IDs:** <code>WM.SYS.WEBMINLOG.VIEW</code>, <code>WM.SYS.WEBMINLOG.CONFIGURE</code>, <code>WM.SYS.WEBMINLOG.MUTATE</code>.

## What the inspected implementation actually does

### Persistent files, validation and apply are separate operations

| Observed pattern | Evidence | Consequence for Broker/SDK |
| --- | --- | --- |
| Module code parses OS-specific files into local hashes, edits line ranges, uses Webmin file locks/tempfile writers, then invokes a configured daemon/service apply path. | [hosts parser and edits](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/net-lib.pl#L49-L152); [mount transaction branches](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mount/save_mount.cgi); [SSH access writes](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_access.cgi). | Preserve file provenance and expected generation. Do not flatten saved state into current runtime state or make a generic file editor the administration API. |
| Configuration backends differ even within Linux. Current net code selects distribution files, NetworkManager, Netplan or dhcpcd. NetworkManager updates mix native-tool connection creation with keyfile edits; Netplan preserves unrelated YAML directives. | [backend selection](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/net-lib.pl#L11-L47); [NetworkManager save](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/nm-lib.pl#L130-L279); [Netplan preservation/deletion](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/net/netplan-lib.pl#L283-L408). | Identify the authoritative manager and scope first. Prefer its typed IPC; do not concurrently edit keyfiles, generated resolv.conf and kernel addresses. |
| Systemd has separate runtime/file state and system/user managers. It batches list/show queries and distinguishes persistent from generated/transient provenance. | [inventory](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/systemd-lib.pl#L443-L543); [listed versus creatable types](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/systemd-lib.pl#L3627-L3657); [per-unit actions and ACL checks](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/mass_units.cgi). | Reuse existing Linux typed actions; enrich their identity, properties, dependencies, jobs, owner and log relations rather than add a second service convention. |
| Systemd validation uses temporary same-basename unit files and systemd-analyze verify when available. If analyzer is absent, that helper returns success without external validation. | [verification behavior](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/systemd-lib.pl#L1561-L1635). | Report validator presence, version, warnings and scope explicitly. “Saved” or “validation skipped” is not “configuration is semantically safe.” |
| GRUB generation writes sibling temporary output, checks non-empty/generated syntax, leaves live menu untouched on failures, then writes live target through a locked tempfile writer. | [generate/check/replace](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/grub2/grub2-lib.pl#L3152-L3224). | Good pattern for exact staged candidate validation. This still cannot prove next boot succeeds; loader installation and firmware changes need separate risk/approval. |
| nftables preserves table/include ownership, rejects collisions with externally managed active tables, strips global flush from expanded apply input, and checks a managed-table transaction before loading it. | [include/ownership preservation](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/nftables-lib.pl#L4302-L4393); [scoped apply/check](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nftables/nftables-lib.pl#L4447-L4538). | Model ruleset owner and table identity. Do not flush another manager's rules or infer that syntax validation proves management reachability. |
| iptables uses restore --test, saved/direct modes and distro persistence, with explicit fail2ban f2b-chain preservation logic. | [apply/preserve](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/firewall-lib.pl#L485-L548); [restore test](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewall/firewall-lib.pl#L635-L643). | Treat shared firewall ownership as first-class conflict, not a special-case chain-name patch in a new provider. |
| Firewalld docs say reload; inspected apply method calls init::restart_action and restarts configured dependents. | [published FirewallD guide](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/firewalld.md); [actual apply path](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/firewalld/firewalld-lib.pl#L287-L317). | Expose exact native lifecycle and affected services. Prefer [documented D-Bus reload/checkPermanentConfig](https://firewalld.org/documentation/man-pages/firewalld.dbus.html) when that daemon owns policy. Runtime-only state is lost on reload unless persisted. |
| SSH save_access writes and apply/restart path do not themselves run sshd -t. Restart can target a socket unit or issue HUP/configured restart command. | [save path](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_access.cgi); [apply path](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/apply.cgi); [socket-aware runtime path](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/sshd-lib.pl#L340-L422). | Add deliberate bounded [OpenSSH -t/-T validation](https://man.openbsd.org/sshd.8) before any future SSH apply. Do not generalize this observed path into a claim about all Webmin validation. |
| Fail2ban merges .local files over .conf and exposes active jail statistics/unban operations. Action configuration can invoke root-authority commands. | [override merge](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/fail2ban-lib.pl#L77-L145); [jail status](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/list_status.cgi); [unban helpers](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fail2ban/fail2ban-lib.pl#L784-L805). | Preserve vendor/local origin, expose secret-safe policy and make action editing an executable-policy privilege. |
| PAM parser explicitly ignores extended bracket-control lines. | [PAM parser](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pam/pam-lib.pl#L10-L57). | Preserve unknown syntax and report incomplete interpretation. Do not publish a falsely complete “effective authentication stack.” |
| Btrfs quota disable removes filesystem-wide qgroup settings; Webmin requires confirmation and broad filesystem scope. | [Btrfs help](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/help/btrfs.html); [authorization/confirmation](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/quota/btrfs_action.cgi). | Subvolume-scoped access does not authorize filesystem-wide quota changes. Keep UID/GID quota, qgroup accounting and referenced/exclusive limits distinct. |

Unit creation/drop-in editing, cron definitions, PAM stacks, fail2ban actions, inetd/xinetd executables, mailcap handlers and boot scripts can all grant execution authority. A typed form does not make these low-risk operations. Their future write privileges must be stronger than ordinary viewing or restarting an existing approved service.

### Cluster fanout is useful reference, not a transaction protocol

| Observed behavior | Pinned source | Design implication |
| --- | --- | --- |
| Registry stores target ID, host/port/TLS, groups, RPC mode and login credentials. Group membership is resolved from registry records. | [registry fields](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/servers-lib.pl#L69-L107); [access/groups](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/servers-lib.pl#L195-L228). | Enrollment identity and authority must be independent of mutable hostname, labels and OS machine IDs. Credential values never enter ordinary inventory. |
| Cluster copy requires fast RPC; forks once per target, creates directories, remote-writes files and compares destination size. It then applies UID/GID/mode and can run local/remote hooks. | [copy fanout and size-only verification](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-copy/cluster-copy-lib.pl#L62-L263). | Use bounded target concurrency, content digests, staged same-filesystem replacement, per-file metadata policy and explicit postconditions. Size equality is not integrity proof. |
| Cluster cron schedules centrally, uploads input, executes remotely as selected account, captures output and reads results in target order. | [scheduled fanout](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-cron/cluster-cron-lib.pl#L79-L194). | Model central schedule versus target execution separately. Emit results as ready without head-of-line blocking. Do not pretend jobs are installed on every target. |
| Cluster shell executes arbitrary command through remote_eval, buffers combined output per target and saves history. | [shell fanout](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-shell/run.cgi). | Reuse target grouping/result shape only. Do not add remote_eval, a root-shell capability, or arbitrary user-provided remediation text. |
| Cluster software caches remote package inventories, checks common package-system compatibility, defines parallel_max=20 and ships serial installation path. | [cache/compatibility/fanout](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/cluster-software-lib.pl); [parallel path](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/do_install.cgi); [serial path](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-software/do_install_serial.cgi). | Freeze target and package plan generations; make stale/unreachable targets explicit; implement canary/batch policy in orchestrator, not Broker. |
| Cluster users need compatible account-file formats and have per-field “do not change” controls. Synchronization creates missing records, not full convergence/deletion. Independent host failures do not undo successful hosts. | [official detailed semantics](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/cluster-users-and-groups.md); [sync implementation](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-useradmin/sync.cgi). | Separate desired field mask from discovered state, resolve numeric identity per host, show plan/diff and never claim cross-host atomicity. |
| Cluster password code refreshes each target account, hashes on that target and passes plaintext to remote provider/hooks. | [password fanout](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cluster-passwd/cluster-passwd-lib.pl#L71-L143). | Use non-persisted, separately scoped secret input. Audit only reference, policy and result. Repeating after lost acknowledgment can re-run hooks and is not automatically idempotent. |
| Status checks distinguish service down, not installed, RPC error and timeout. Every execution host is handled separately with up to 60-second alarm. | [per-host status semantics](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/status-lib.pl#L133-L239); [execution-host versus command-host docs](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/system-and-server-status.md). | Maintain distinct agent reachability, resource health and probe location. Unreachable does not mean stopped or safe to restart/fail over. |

The status directory contains **55 built-in *-monitor.pl files** at this source revision: [alive](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/alive-monitor.pl), [apache](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/apache-monitor.pl), [bind8](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/bind8-monitor.pl), [change](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/change-monitor.pl), [consume](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/consume-monitor.pl), [dhcpd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/dhcpd-monitor.pl), [dns](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/dns-monitor.pl), [dovecot](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/dovecot-monitor.pl), [du](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/du-monitor.pl), [exec](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/exec-monitor.pl), [fail2ban](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/fail2ban-monitor.pl), [file](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/file-monitor.pl), [firewalld](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/firewalld-monitor.pl), [ftp](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/ftp-monitor.pl), [hostsentry](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/hostsentry-monitor.pl), [http](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/http-monitor.pl), [iface](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/iface-monitor.pl), [imap](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/imap-monitor.pl), [inetd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/inetd-monitor.pl), [init](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/init-monitor.pl), [ldap](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/ldap-monitor.pl), [load](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/load-monitor.pl), [mailq](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/mailq-monitor.pl), [mailserver](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/mailserver-monitor.pl), [memory](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/memory-monitor.pl), [mon](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/mon-monitor.pl), [mysql](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/mysql-monitor.pl), [nfs](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/nfs-monitor.pl), [oldfile](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/oldfile-monitor.pl), [phpini](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/phpini-monitor.pl), [ping](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/ping-monitor.pl), [portsentry](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/portsentry-monitor.pl), [postfix](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/postfix-monitor.pl), [postgresql](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/postgresql-monitor.pl), [proc](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/proc-monitor.pl), [proftpd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/proftpd-monitor.pl), [qmailadmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/qmailadmin-monitor.pl), [query](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/query-monitor.pl), [raid](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/raid-monitor.pl), [reboot](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/reboot-monitor.pl), [rssh](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/rssh-monitor.pl), [samba](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/samba-monitor.pl), [sendmail](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/sendmail-monitor.pl), [sensors](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/sensors-monitor.pl), [slapd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/slapd-monitor.pl), [smtp](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/smtp-monitor.pl), [space](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/space-monitor.pl), [squid](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/squid-monitor.pl), [sshd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/sshd-monitor.pl), [sslcert](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/sslcert-monitor.pl), [tcp](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/tcp-monitor.pl), [traffic](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/traffic-monitor.pl), [usermin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/usermin-monitor.pl), [webmin](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/webmin-monitor.pl), [xinetd](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/xinetd-monitor.pl). This is a file inventory, not an assertion that all are installed, exposed or supported on every OS. Module-provided monitor plugins also exist; for example [SMART status monitor](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/smart-status/status_monitor.pl). The complete application-monitor catalogue belongs to the companion document. Here the important extracted model is **monitor definition → execution host → probed resource/endpoint → per-host evidence → transition → separately authorized remediation**.

### Observation and audit limitations to preserve, not hide

- [System Status](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/system-status/system-status-lib.pl#L25-L148) caches a shared snapshot and [historical counters](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/system-status/system-status-lib.pl#L166-L263) records selected aggregates. Historical network collection contains legacy interface-name/ifconfig assumptions. A new collector should enumerate actual interface identities and counter generations, not copy those assumptions.
- [Journal follow](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/logviewer/view_log_progress.cgi) launches a pipe to journalctl, optionally grep. The browser uses fetch abort; this path does not provide durable typed cancel acknowledgment or source cursor replay. A new native stream must do so explicitly.
- [Action-log rollback](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/rollback.cgi) restores selected file/link before-images. It does not undo package maintainer scripts, account/home deletion, external commands, firmware writes or live daemon state. The before-images themselves may hold secrets and require protected retention.
- [Filesystem Backup](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fsdump/backup.pl#L10-L97) detects concurrent runs through processes, records PID/start/end/status and optionally verifies backup. A completed archive is not proof of application consistency; restore correctness needs its own plan and evidence.
- [Update candidates](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/package-updates/package-updates-lib.pl#L565-L633) carry old/new version/epoch, security and held/source fields. [Reboot/progress evidence](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/package-updates/package-updates-lib.pl#L842-L915) is backend-specific. A package “security” flag is not a CVE scan. Repository refresh can contact network and mutate caches; keep it separate from a read-only installed snapshot.
- The old [Running Processes article](https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/running-processes.md) contains inconsistent nice-level examples and a load-average interval typo. Use OS semantics: **lower numeric nice means higher CPU priority**; the current historical collector names load1/load5/load15. Do not transplant tutorial mistakes into typed API help.

## Native implementation options and stability

This table recommends **where evidence should come from**, not broad feature implementation. Prefer one authoritative provider per resource, use documented OS IPC/syscalls and publish honest unavailability. A daemon-mediated D-Bus API avoids client command parsing, but its daemon may itself run tools; it is not a claim of a command-free end-to-end stack.

| Domain | Native first choice | Stability, limits and privilege | Performance/safety consequence |
| --- | --- | --- | --- |
| Processes and targeted signals | Native procfs/libproc-style observation; Linux [pidfd](https://man7.org/linux/man-pages/man2/pidfd_open.2.html) for stable process handles and signals. | Linux pidfd_open dates to 5.3; flags vary by kernel. A numeric PID alone is not action identity. Ownership, hidepid and ptrace restrictions affect fields. Darwin is a separate public-API provider. | Share one snapshot; lazily enrich file/socket/trace detail. Recheck start identity and use handle-based signal path where possible. Do not bulk-read environment by default. |
| System and user units | [systemd1 Manager/Unit/Job](https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.systemd1.html) over D-Bus. Use [login1](https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.login1.html) for sessions/linger and power policy. | Documented interfaces expose state, properties, dependencies, job IDs and signals. Introspect methods/properties per installed version. User manager needs explicit principal/bus scope; root/polkit apply to system actions. | One bus connection per authority/scope, batched property reads and subscriptions. Existing Broker systemd typed actions remain canonical. |
| Logs | [sd-journal](https://www.freedesktop.org/software/systemd/man/latest/sd_journal_open.html) query, cursor/seek and notification FD; native bounded file reader for text logs. | Open only authorized namespaces/files. sd_journal_open silently ignores inaccessible journal files, so success alone cannot prove full visibility. Cursors can outlive retained entries. Journal objects are not usable after fork. | Cursor-based pages and follow, bounded data/cancel semantics, rotation-aware file identity. Do not tail/grep whole files each refresh. |
| Live interfaces/routes | [rtnetlink](https://docs.kernel.org/netlink/specs/rt-link.html) dump plus multicast events. | Kernel UAPI, with optional attributes and kernel-dependent features. Namespace and interface identity are explicit. CAP_NET_ADMIN required for relevant mutations. Not a persistent profile manager. | One snapshot plus events; counters are typed integers. Detect overrun and interrupted dumps, then resnapshot. No global multicast sequence guarantee is invented. |
| Persistent connections | [NetworkManager D-Bus](https://networkmanager.dev/docs/api/latest/gdbus-org.freedesktop.NetworkManager.html) when authoritative. [Checkpoints](https://networkmanager.dev/docs/api/latest/gdbus-org.freedesktop.NetworkManager.Checkpoint.html) provide device-scoped timed rollback. | Optional daemon, version/capability gated. Checkpoint rollback is scoped to recorded devices/state, not every external file or firewall change. Do not require NetworkManager on an unmanaged server. | Apply via owning manager; retain profile UUID and generation. Coordinate but do not conflate runtime link state and saved connection. |
| Hostname and resolver | [hostname1](https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.hostname1.html) for supported host identity policy; DNS through owning connection/resolver manager. Lossless typed hosts-file edit only when file-owned. | Static, transient and pretty hostname differ. Hostnamed signals do not mean every external file edit was observed. Generated resolv.conf is not authoritative configuration. | Retain origin and external-change conflict. Avoid rebuilding unrelated files or overriding a manager's generated state. |
| Block and mount topology | sysfs/udev-style device topology; [mountinfo](https://man7.org/linux/man-pages/man5/proc_pid_mountinfo.5.html) and statvfs/statfs. Optional [UDisks2 drive model](https://storaged.org/doc/udisks2-api/latest/gdbus-org.freedesktop.UDisks2.Drive.html) and other installed manager interfaces. | Mount IDs may be reused and are namespace-scoped. A physical drive can have several block paths; UDisks explicitly distinguishes Drive from Block. Provider/polkit availability varies. | Join drive → paths → partitions → holders → filesystem → mounts once. Avoid filesystem walks merely to show capacity. |
| Filesystem and volume writes | Optional authoritative UDisks2 or [lvmdbusd](https://www.man7.org/linux/man-pages/man8/lvmdbusd.8.html) provider, with enumerated typed actions. | lvmdbusd is a root-running optional LVM D-Bus daemon, not universal OS API. Low-level device-mapper state alone cannot safely replace LVM metadata allocation. Do not base new work on obsolete liblvm2app. | Read-only graph first. Use provider jobs and explicit irreversible preflight; no hand-written raw partition/LVM metadata shortcuts. |
| Linux MD RAID | [documented md sysfs and ioctl interface](https://docs.kernel.org/admin-guide/md.html) for state and supported operations. | Array creation/assembly includes persistent metadata semantics and userspace responsibilities; kernel docs explicitly require userspace creation tools. Force-assembling dirty degraded arrays can corrupt data. | Publish degraded/resync/member evidence cheaply. Keep create/reshape/zero-superblock behind complete holder/boot/backup checks. |
| Traditional and Btrfs quotas | [quotactl/quotactl_fd](https://man7.org/linux/man-pages/man2/quotactl.2.html); [Btrfs ioctl families](https://btrfs.readthedocs.io/en/latest/btrfs-ioctl.html) plus [qgroup sysfs state](https://btrfs.readthedocs.io/en/latest/ch-sysfs.html) where present. | quotactl_fd is Linux 5.14+. XFS has its own quota operations. Btrfs qgroup state is filesystem-wide and feature/version-dependent; structures require zeroed unused fields. | Avoid parsing edquota output in new native provider. Preserve raw byte/inode units, quota type, accounting mode and consistency status. |
| Hardware and sensors | Direct documented sysfs/procfs/firmware interfaces, device events and [hwmon ABI](https://docs.kernel.org/hwmon/sysfs-interface.html). | Individual attributes can be optional/testing ABI. Raw voltage readings may need board-specific scaling; kernel docs recommend libsensors for configured conversion/labels. No claim that every sensor is calibrated or a CPU sensor. | Enumerate device topology on change; poll volatile readings separately. Expose raw value/unit, label and calibration provenance. Sensitive serials/UUIDs require access policy. |
| Firewalld | [documented runtime/config D-Bus interfaces](https://firewalld.org/documentation/man-pages/firewalld.dbus.html) when daemon owns firewall. | Runtime/permanent scopes differ; reload can discard runtime-only state. Direct interface is deprecated. Introspect supported zone/service/policy methods and polkit authorization. | Do not combine firewalld edits with raw nft/iptables ownership of same policy. Use granular source/zone actions and explicit reload lifecycle. |
| Raw nftables | Kernel nf_tables netlink UAPI through compatible implementation, or an external authoritative daemon over IPC. | [libnftnl is GPLv2+](https://netfilter.org/projects/libnftnl/); library choice needs approval, not an automatic MIT dependency. Keep table family, owner and transaction scope. | Batch rule/set operations and validation. Atomic kernel acceptance does not guarantee connectivity or persistence; use independent rollback/reachability check. |
| Time | [timedate1](https://www.freedesktop.org/software/systemd/man/latest/org.freedesktop.timedate1.html); clock_gettime/adjtimex and explicit authorized clock/RTC APIs for supported fallback providers. | Timezone, NTP enablement and clock steps differ. timedate1 does not emit system-clock-change events; docs point to timerfd cancellation-on-set. Stepping time affects logs/certificates/schedules. | Keep monotonic operation time separate from wall time. Show actual sync evidence, never copy unauthenticated port-37 fallback. |
| Accounts and directory identity | NSS public records for read, logind sessions; schema-aware LDAP protocol adapter; separate platform-owned writes. | NSS has no portable account creation API. Local numeric ID, directory DN and fleet logical account differ. PAM verification is not a universal native parser operation. | Page remote directory reads, avoid hidden binds on host snapshot, exclude hashes/private keys/secret-bearing attributes. Separate home/ownership side effects. |
| SSH, bootloader and textual policy | Read structured, losslessly preserved definitions. Use native service API for lifecycle. If necessary, a **separately approved, bounded, allowlisted tool provider** performs [sshd -t/-T](https://man.openbsd.org/sshd.8) or GRUB generation/check. | No stable general native OpenSSH/GRUB administration API was established in this research. Such tool providers are command-backed, not advertised as native. Unit/PAM/boot definitions can execute code. | Report validator coverage and skipped validation. Preserve Include/Match/vendor/generated context and alternate access. No hidden shell fallback or arbitrary command string. |
| Backup/restore | [libarchive streaming API](https://www.libarchive.org/) for explicitly supported archive formats and policies; dedicated filesystem snapshot or external backup provider for consistency. | libarchive uses BSD licensing, but archive format support is not application consistency, tape orchestration or Bacula equivalence. Preserve sparse files, ACLs, xattrs and link policy only when supported/declared. | Stream data without staging whole archive in RAM. Validate restore paths and identity; do not silently archive secrets or upload inventory. |
| BSD/Solaris/legacy stacks | Separate documented native adapters where justified; otherwise explicit read-only/unsupported capability. | FreeBSD GEOM/ZFS, Solaris SMF/libscf/zones and old IPFW/IPFilter/dialup APIs do not equal modern Linux/Darwin capabilities. They require their own version/security design. | P2 compatibility work; keep absent providers cheap and truthful. Do not mutate systems merely to make inventory available. |

## Proposed administration data model

Broker should own typed local observations, source identity and authorized local actions. SDK should own transport, reconstruction, typed query ergonomics and action observation. Console and future IDE should own presentation, explicit selection, diff review and confirmation; neither should scrape commands or reimplement collectors. A separate orchestrator should own target-set expansion, fleet schedules, rollout safety and durable cross-host coordination.

### Entities and stable keys

| Entity | Proposed identity and important fields | Relations and caveats |
| --- | --- | --- |
| Authority / Target / AgentSession | Enrollment authority ID, stable target ID, transport session, boot identity, manager generation, OS/provider capabilities. | Labels, hostname, machine-id and hardware UUID are evidence, not sole authority. Cloned machines can share IDs. |
| Principal / Group / LoginSession | Target + identity provider + native ID/DN; display name, UID/GID, account state; separate session ID, leader, TTY, remote/local and timestamps. | Primary/supplementary membership, home, service execution identity and session process. Never infer same user across targets from UID/name alone. |
| Process / OpenFile / Socket | Target + boot + PID + native start identity; scoped file/socket identity and observed endpoints. | Parent, owner, group, service/cgroup, session, open file, mount and network namespace. Relations can be incomplete/racy and must carry observed time/confidence. |
| ServiceManager / Unit / NativeJob / Trigger | Target + manager scope/owner/generation + unit native ID; runtime/file/load states, invocation, main process, source fragment/drop-ins. Native job identity is separate. | Requires/wants/after/before, timer/socket/path activation, mounted filesystem, log stream, user manager and privilege. Enablement is not running. |
| Schedule / ScheduledRun | Provider, owner, stable source/definition identity and generation; time expression/timezone, enabled, next-run explanation, typed action reference. Run ID and outcome separate. | Existing cron/at text can be observed; new typed schedules must not smuggle arbitrary root-shell payloads. Central fleet schedule is distinct from per-target timer. |
| ConfigArtifact / ConfigPlan / ApplyReceipt | Enumerated provider path/object, source owner, content digest/version, mode/UID/GID, include/generated/vendor origin; candidate patch and validator evidence. | Reads/writes/applies-to resource edges. Effective runtime configuration may differ from persisted file. Unknown syntax preserved. |
| Drive / BlockPath / Partition / Array / PV / VG / LV / Filesystem / Mount | Native stable ID where available, target/namespace, kernel device generation and major:minor; UUIDs/WWN are qualified evidence. | Drive has several paths; partitions and holders form DAG; array/LV can back filesystem; filesystem can have many mounts/subvolumes. Mount source string is not drive identity. |
| QuotaPolicy / QuotaSubject / Qgroup | Filesystem identity + UID/GID/project or qgroup ID, backend/accounting mode, raw units, usage, limits and grace/consistency. | Btrfs subvolume referenced/exclusive sharing differs from user/group block/inode quotas. Quota disable affects filesystem-wide policy. |
| NetworkNamespace / Link / Address / Route / ConnectionProfile / ResolverPolicy | Target+namespace+link generation/ifindex; persistent profile UUID/provider; address family/prefix; route table/selector/priority. | Physical device, bridge master/member, profile, DHCP provenance, resolver source, listener/socket and control path. Ifindex/MAC/name alone can be reused or changed. |
| FirewallOwner / Ruleset / Table / Chain / Rule / Set / Ban | Provider + namespace + family/table/chain; native handle plus configuration generation, never a bare row index. | Ordered chain rule, jump/goto target, set reference, zone/interface/service binding, external owner, fail2ban jail/IP and saved/runtime state. |
| LogSource / LogEntry / Cursor / Rotation | Source/provider/visibility scope, boot/unit/invocation identity, cursor or file identity+offset, timestamps and structured fields. | Service/process/principal, config/rotation policy and action audit. Cursor unavailable and rotated-away history are explicit gaps. |
| Package / InstalledRecord / Candidate / Repository / Transaction | Ecosystem+native package identity, version/epoch/architecture, installed generation; separately refreshed catalog/solver generation and source. | File owner, dependency, candidate/hold/security metadata, scripts/restarts, transaction and reboot evidence. Do not confuse security flag with vulnerability finding. |
| BackupDefinition / BackupRun / Artifact / RestorePlan | Typed source set, destination reference, format/provider, schedule, consistency level, artifact digest, verification/restore evidence. | Filesystem/config/module/client/storage/pool/volume topology. An archive is not automatically application-consistent or safely restorable. |
| Monitor / ProbeRun / HealthEvidence / Incident | Definition ID, **execution target**, **probed endpoint/resource**, threshold, deadline and visibility; last success/failure and observation age. | Agent reachability, health, reason and remediation are separate. A remote TCP monitor can run on target A and probe target B. |
| Operation / ChildOperation / AuditReceipt / SecretReference | Actor, approved capability, exact target/resource generation, input digest excluding secret, native job IDs, phase/result, rollback availability and correlation ID. | Fleet operation owns frozen child target set. Secret reference carries scope/presence/fingerprint only. Audit receipts are not secret backups or kernel audit substitutes. |

### Typed operation shape

A future operation should use a named capability and typed arguments bound to an explicit target/resource, expected generation and caller principal. The planning result should include affected resources, required privilege, validators, predicted reload/restart/disconnect, irreversible side effects, rollback availability and postcondition checks. Commit should reference that reviewed plan, not accept a new shell fragment or different target list.

For file-based policy, retain raw file origin and a lossless parse alongside typed recognized fields. A generic “rewrite complete configuration from normalized rows” will lose comments, Include/Match semantics, vendor defaults or unknown directives. A generic “run after save” hook is not an acceptable replacement for a typed apply action. Account/home deletion, boot-loader install, package scripts, filesystem formatting and firewall control-plane changes need explicit risk tiers.

## Event, continuity and cancellation contract

These are proposed cross-consumer semantics, not claims about Webmin transport or a new active Broker endpoint.

1. **Observation envelope.** Carry authority ID, target ID, boot identity, provider/scope, source generation, Broker sequence, observed monotonic and wall times, visibility/redaction, freshness and partial/error status. Do not replace missing/denied data with zero, empty healthy list or “not installed.”
2. **Snapshot plus changes.** Subscribe before or around initial snapshot, buffer/reconcile concurrent changes, then publish an explicit snapshot boundary. For systemd use native manager/unit/job signals; for rtnetlink handle interrupted dumps, ENOBUFS/overrun and interface recreation. Broker-assigned stream sequence is not a guarantee that kernel multicast never lost data.
3. **Loss and resync.** Emit a continuity-lost boundary with cause; rebuild authoritative snapshot and start a new generation. SDK must not silently stitch incompatible generations, boot epochs, manager bus ownership or namespace identities. Existing local-process backpressure/ordered-drain fixes remain prerequisites, not proof of all source continuity.
4. **Journal and text logs.** Preserve native journal cursor and boot context. If cursor entry is no longer retained, return an explicit gap/closest-position choice. For text files track device/file ID and offset, detect rename/replacement/truncation and reconcile directory watchers. A watcher event is a hint, not proof of every line. Bound source reads, consumer queues and retained history.
5. **Volatile counters.** Carry counter width/unit, sample interval, native reset/boot/interface generation and monotonic delta time. Never compute a rate across counter reset, wrap or topology replacement. Sensor/device hotplug and volatile sensor values have different update cadences.
6. **Operation observation.** Use durable operation ID and, where available, native job ID. Expose requested → authorized → planned → accepted → running/applying → verifying → terminal phases, with partial/failed/unknown states. Receipt acknowledges what actually happened, not merely that HTTP request returned.
7. **Cancel is typed.** Cancelling an SDK subscription stops observation, not OS work. Cancelling a queued native job, asking a running backup to stop, and cancelling unstarted fleet children are different operations. systemd CancelJob does not reverse a completed start. Package database critical sections must not be killed because a UI view closed or timeout expired.
8. **Unknown outcome.** Transport loss after dispatch leaves “outcome unknown” until reconciled by native job/resource state or durable receipt. Do not blindly retry password changes, installs, restore, reboot, formatting or copy hooks. After reboot, reconnect to same enrolled target and compare boot evidence before declaring successful transition.
9. **Fleet concurrency.** Freeze resolved targets before authorization/commit. Use bounded workers and per-target streams; retain ready results without target-order head-of-line blocking. Stop new work on configured safety threshold; report successful, failed, skipped, cancelled and unknown children separately. No atomic multi-host rollback is promised.
10. **Presentation parity.** SDK exposes same fields, relations, cursors, diffs and receipts to Console and IDE. Presentation can request detail, choose explicit target, cancel observation and review plan; it does not own data collection, silently select remote authority or translate arbitrary shell text into actions.

## Authorization, rollback and idempotency

| Concern | Required behavior | Why source comparison matters |
| --- | --- | --- |
| Capability scope | Authorize view/observe/configure/mutate independently, scoped to target, manager/user namespace, resource and named action. Default to read-only discovery. | Webmin ACLs range from per-user UID switching to per-table/system-user unit rights; a single “admin” bit loses this useful granularity. |
| Privilege boundary | Use unprivileged collectors where possible and a small named-action privileged path. Service-unit/PAM/cron/boot configuration is executable policy. Do not grant root command strings. | [fine-grained system/user ACL keys](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/systemd/systemd-lib.pl#L54-L88) and [process UID/ACL behavior](https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proc/proc-lib.pl) show why source permissions and operation semantics both matter. |
| Plan precondition | Bind reviewed plan to exact provider/resource identity and generation, not display label or line index. Reject stale plan before mutation. | Cluster caches and file-row indices can drift; out-of-band edits are documented. |
| Config validation | Stage exact candidate, validate with correct provider version/scope, collect warnings/skipped coverage, then commit/apply/verify. Preserve unknown syntax and includes. | Systemd analyzer can be absent, SSH apply path lacks local validator, PAM skips syntax, and GRUB checks generated output. There is no universal boolean “valid config.” |
| Locking and concurrency | Serialize overlapping local resource mutations; acquire affected resource locks in deterministic order. Respect native daemon/package locks and external manager ownership. | Webmin file locks are useful but cannot alone serialize independent managers or multi-file/runtime workflows. |
| Secrets | Keep credential material out of snapshots, events, exports, URLs and audit payloads. Use short-lived secret input with explicit scope; store only reference/presence/fingerprint. Protect config before-images. | Webmin edits password, CHAP, LDAP, SSH and HA secret-bearing state; cluster password passes plaintext to hooks. |
| Rollback | Declare exact rollback scope and prerequisite. Config restore may be possible; package scripts, user/home deletion, formatting, reshape and firmware changes may be irreversible. Rollback itself requires a reviewed, conflict-checked action. | Webmin action rollback restores files/links, not side effects. Restoring old config without restarting/validating service is not restored runtime state. |
| Network safe apply | Arm rollback before touching management path. Commit only after independent reachability and expected native state; keep out-of-band/alternate access requirement visible. | Firewall syntax acceptance and manager return value do not prove connection survival. NetworkManager checkpoint is useful but not whole-host transaction. |
| Idempotency | Use caller request token and input/target-generation digest for ledger deduplication. Declare per-action semantics: ensure-enabled can be repeatable; create-at, run-backup, password hooks, install or reboot are not automatically so. | RPC failure can happen after side effect; repeating arbitrary commands cannot provide exactly-once semantics. |
| Destructive storage | Prove holder/mount/swap/root/boot/HA ownership and exact device generation, supported filesystem resize direction and backup/restore readiness. Approval names exact targets. | Source storage controls can zero superblocks, shrink LV, create filesystems or install boot loader; UI confirmation is only one layer. |
| Cluster consistency | Authorize each child independently, use frozen target set and generation, check compatibility, stage canary/batches and retain durable per-target receipts. | Webmin continues successful hosts after others fail. “Some succeeded” must never collapse into whole-operation success. |
| Remediation ownership | Distinguish service unhealthy, agent unreachable and monitoring failure. Check maintenance/HA owner and fencing state before competing remediation. | Heartbeat module alone establishes neither fencing nor split-brain-safe action authority. |

## Prioritized improvements and concrete acceptance evidence

These are research-backed work candidates. They are not implementation promises, stubs or system changes in this assignment.

| Priority | Improvement | Home | Evidence needed before calling it complete |
| --- | --- | --- | --- |
| P0 | Enrich service and process observations with native manager scope, file/runtime state, dependencies, triggers, user manager, native jobs and log/resource joins. | Broker models/providers; SDK typed graph/query; Console/IDE presentation. | Same resource IDs across snapshot/detail/actions; explicit partial/denied fields; no second systemd action convention; read path avoids per-unit child commands. |
| P0 | Add native typed journal query/follow and explicit source continuity. | Broker + SDK. | Cursor resume/gap behavior, boot/unit/visibility filters, cancellation cleanup and bounded queues exposed equally to both consumers. |
| P0 | Add read-only block/hardware/firmware/sensor graph before storage writes. | Broker + SDK; Console/IDE topology views. | Drive versus block path, holder/mount graph, UUID/generation scope, unsupported attributes and raw sensor units remain visible; no scan of user file contents. |
| P0 | Publish provider/capability/freshness/visibility context for every domain. | Broker + SDK. | Unsupported versus absent versus denied versus stale distinguished; no command fallback hidden behind a native label; source loss causes resnapshot boundary. |
| P1 | Add common plan/validate/commit/apply/verify receipt semantics for carefully selected typed changes. | Broker local actions; SDK ergonomics. | Stale-plan rejection, validator evidence, explicit lifecycle and rollback scope; secret-safe audit; no arbitrary file or shell endpoint. |
| P1 | Add safe network/firewall proposals through authoritative managers with timed rollback. | Broker; orchestrator for independent connectivity proof. | External-manager conflict, active/persistent separation, checkpoint/rollback state and protected management-path postcondition. |
| P1 | Add schedule/run and backup/artifact observation, then selected approved typed schedules and backup operations. | Broker local provider; separate fleet orchestrator. | Owner/timezone/next-run/execution identity, bounded output/cancel, no duplicate concurrent run, consistency and restore-path evidence. |
| P1 | Add secret-safe account/session/policy observations and narrowly scoped account operations. | Broker + SDK. | Local/directory identities and side effects separated; no hashes/private keys/bind secrets in exports/events; home/ownership change reviewed independently. |
| P1 | Add package candidate/hold/repository/solver provenance with companion package research. | Broker ecosystem providers; SDK; orchestrator rollout. | Installed versus refreshed catalog scopes distinct; network/cache consent, locks, scripts/restarts/reboot evidence and stale-plan rejection. No vulnerability-scan equivalence claim. |
| P1 | Add fleet target-set/operation ledger and approved health-to-remediation policy outside Broker. | Orchestrator + SDK, local typed endpoints in Broker. | Frozen targets, capability check per host, canary/batch limits, per-target durable result, unknown-outcome reconciliation and explicit HA ownership. |
| P2 | Consider destructive partition/RAID/LVM/filesystem/bootloader operations only after graph and transaction prerequisites. | Broker dedicated providers; SDK; orchestrator policy. | Exact stable target, irreversible approval, supported resize direction, alternate access/restore proof, recovery evidence and honest no-rollback outcome. |
| P2 | Legacy BSD/Solaris/dialup/NIS/PPTP/firewall compatibility and Webmin/Usermin product rollout patterns. | Separate optional providers/orchestrator; no default root shell. | Real supported-version/native interface evidence, explicit unsupported behavior and migration benefit. Do not claim Linux/Darwin parity from old manifest predicate. |

The JSONL includes named plan records <code>WM.SYS.PLAN.*</code> for capability discovery, resource relations, journal continuity, source generations, configuration transactions, safe network apply, operation receipts, frozen fleet plans, typed schedules, package provenance, secret references, destructive storage and HA authority boundaries.

## Coverage checklist and unresolved limits

- **System 27/27:** process inspection/control/tracing; startup/service providers; modern system/user units; inittab; Solaris SMF; one-shot and recurring schedules; logs/search/follow/rotation; shared metrics/history; package inventory/updates/repositories/holds; local/LDAP accounts/passwords; PAM; Solaris RBAC/projects; mounts/swap; traditional and Btrfs quotas; filesystem backups; Bacula boundary; Solaris zones; MIME handlers; installed documentation.
- **Hardware 14/14:** Linux/FreeBSD/Solaris disk partition modules; GRUB 2; direct hardware/firmware/security/sensor inventory; LVM, MD RAID and SMART; iSCSI initiator and three distinct target backends; printing boundary; system/RTC/timezone/synchronization.
- **Networking 29/29:** active/persistent interface/address/bridge/route/DNS/hosts state; packet-accounting effects; Linux/AIX/BSD/HP-UX/IRIX/Solaris NFS variants; NFS identity mapping; iptables/ip6tables/nftables/firewalld/IPFilter/IPFW/Shorewall/Shorewall6; fail2ban/TCP wrappers/Kerberos; inetd/xinetd; ADSL/PPP/dial-in/PPTP client/server; IPsec; NIS; stunnel.
- **Cluster 9/9:** scheduled copy and scheduled central fanout; arbitrary shell reference and explicit rejection as Broker shape; package set/version comparison/install/remove; users/groups synchronization and password changes; Webmin/Usermin modules/themes/ACL/config/upgrades; legacy Heartbeat topology/resource policy.
- **Contexts 5/5:** SSH requested host security, target registry, Webmin action log/file rollback, module configuration backup and health monitoring/remediation context.
- **Detailed category omissions: 0.** Eight application boundaries are covered and cross-linked rather than omitted. Forty-three other root manifests are explicitly partitioned outside detailed ownership above.
- **Documentation limits:** 60 category modules map to published articles, 10 use bundled help, 8 use official manifest descriptions plus source, and logviewer uses related article plus current source. Missing docs are not replaced with guessed URLs or unsupported claims.
- **Execution limits:** Static/public source research only. No public Webmin code, app, installation script, build, test, linter, formatter, package solver, system inventory probe or mutation ran. No real OS/version/privilege compatibility, rollback, native collector latency, memory use or fleet recovery outcome was measured here.
- **Reference versus recommendation:** Every current feature is linked to actual module and implementation evidence; proposed native provider design remains explicitly unimplemented. Native availability, licensing, platform/version and privilege requirements require their own future acceptance evidence.

## Artifact schema

Each JSONL line is one feature surface or one explicitly labeled proposal. Required fields are <code>id</code>, <code>category</code>, <code>feature</code>, <code>operations</code> with separate view/observe/configure/mutate arrays, <code>projects</code>, <code>sources</code>, <code>native_facilities</code>, <code>platforms</code>, <code>privilege</code>, <code>current_gap</code>, <code>proposed_home</code>, <code>safety</code>, <code>performance</code>, <code>priority</code> and <code>confidence</code>. Extra fields identify module, pinned revision/version, reference mechanism, documentation status, state fields and relationships. Priority is implementation order, not security severity. Confidence records source/compatibility confidence, not a tested host result.

## Raw netlink is not free nftables syntax parity

The [official nftables implementation overview](https://netfilter.org/projects/nftables/) explains that nft compiles rule syntax into kernel VM bytecode and decompiles retrieved rules back into syntax. Direct nf_tables netlink removes command spawning but does not remove compiler/decompiler complexity or make every raw rule safely editable. A native provider must preserve unrecognized expressions and ownership, expose exactly supported typed operations, and use an authoritative external manager/provider for any broader supported policy surface. No full native nft language implementation or performance result is claimed here.

