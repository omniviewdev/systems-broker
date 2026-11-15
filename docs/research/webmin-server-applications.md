# Webmin server applications, tools, and administration: source-backed capability catalogue

Research date: 2026-11-14. This is a feature catalogue and native implementation plan, not a running integration or permission to change a server.

## Findings at a glance

The pinned tree contains **27 Servers modules, 10 distributable Tools modules, and 9 Webmin administration modules** in this scope. Eight application daemons from the System/Hardware/Networking boundary are also covered in depth: Bacula, three distinct iSCSI targets, printing, NIS, PPTP, and stunnel. This yields **54 manifest dispositions**. Help is documentation-only; **53 modules contribute 353 feature records** to [the matching JSONL catalogue](webmin-server-applications.jsonl). The catalogue separates **851 view**, **107 observe**, **493 configure**, and **282 mutate** operation descriptions. These are counts of explicit descriptions, not counts of distinct RPCs, endpoint implementations, or supported daemon versions.

Priority counts are **41 P0**, **234 P1**, and **78 P2**. P0 means foundational safety or high-value observation. It does not mean every referenced mutation is approved for immediate implementation.

The strongest transferable ideas are application-to-service/config/package relationships, scoped delegation, explicit configuration validation/apply, private-data boundaries, asynchronous job receipts, and auditable recovery. The weakest ideas to inherit are arbitrary SQL, shell/PTY access, generic file editors, stored remote root credentials, broad Perl RPC, command-based remediation, and unsafe daemon-wide kill/restart fallbacks.

## Evidence, revisions, and limits

| Source | Pinned evidence | Meaning |
| --- | --- | --- |
| Webmin source | [42d340c8210d7db97d44f7d31b607758cead2552][S001]; commit timestamp 2026-11-14T23:35:21+01:00 | Public upstream checkout; source version file says **2.671**. This is not a claim about any installed server or released package. |
| Webmin source license | [BSD 3-Clause license][S002] | Top-level source license. Bundled third-party assets can have separate licenses. No source code or assets were copied into Broker or Console. |
| Official documentation source | [35be3ede414bac92fb5419de2ec41629c290e722][S003]; commit timestamp 2026-10-18T10:50:53-07:00 | Official site content, including Nginx and Kea pages dated 2026-06-27. Older pages often describe legacy releases. |
| Native daemon/API manuals | Linked per relevant feature and in native-facility section | Current official manuals read on the research date; not a blanket support claim for older local versions. |

Only public source and public documentation were read. No Webmin module, installer, application daemon, database query, network probe, or user-system scan was run. No builds, tests, formatters, or linters were run. Public repositories live under `.research/WebminServerResearch/` for traceability.

The live module-index URL returned HTTP 403. The guessed Bacula module-documentation URL returned HTTP 404. The pinned official documentation repository and actual module source supplied evidence instead. No missing page was treated as proof that a capability does not exist.

Each feature cites actual manifest, official documentation where present, and native command/parser/action paths. Source inventory alone does not prove every old OS default works today. Webmin's `depends` field identifies Webmin module/minimum-version dependencies, not a complete package dependency graph. A manifest `readonly=1` does not mean the module has no writes: the same modules contain explicit mutation endpoints.

### Core, optional, separate-product, and third-party boundaries

* A directory in the pinned Webmin tree is labelled **core-tree** here. Runtime visibility still depends on platform, installation checks, dependencies, and ACLs.
* Exim is a **core-tree integration helper**, not a verified full standalone Exim CGI administration surface. Its directory has domain/alias helpers and `install_check.pl`, but no CGI entrypoints at this revision. [Exim helpers][S004] [installation check][S005]
* Nginx, Kea, and SQLite are present in this current tree. They must not be labelled third-party merely because older module lists omit them. [Nginx manifest][S006] [Kea manifest][S007] [SQLite manifest][S008]
* Virtualmin's multi-service domain/tenant provisioning is a separate product workflow. Core Apache virtual-host editing is not that workflow. Nginx explicitly warns against editing Virtualmin-owned enabled states outside Virtualmin. [Apache docs][S009] [Nginx docs][S010]
* Cloudmin/OC-manager node-group features are optional integrations. Bacula checks for `node-groups`; it does not make all cloud, VM, or fleet features core Webmin. [Bacula integration checks][S011]
* Usermin is a separate product. Its bundled **configuration module** is counted; Usermin-only user applications are not silently imported.
* Core monitoring handlers can depend on optional/absent legacy modules. HostSentry, PortSentry, and mon handlers do not prove those daemons or their administration modules are bundled.
* `ui-demo/module.info` explicitly says the gallery is not part of the distribution. It is excluded from the ten Tools modules and from backend features. [UI demo disposition][S012]
* The downloadable third-party module ecosystem, Virtualmin editions, Cloudmin, and commercial extension features are not inferred from a similarly named core directory. No GPL/AGPL or other frontend code/assets are proposed for import.

## Complete module coverage checklist

The following checklist covers every module manifest in the assigned categories plus the eight delegated daemon modules. The broader 79-module OS/network/storage/cluster checklist belongs to [Webmin system and network research](webmin-system-network.md). This document owns the deeper application management detail for the eight boundary daemons.

| Covered module | Category / disposition | Webmin module dependencies | Exact reference OS declaration | Feature records |
| --- | --- | --- | --- | --- |
| [Apache Webserver (`apache`)][S013] | servers / core-tree; runtime prerequisites apply | none declared | solaris *-linux aix hpux freebsd osf1 irix unixware openserver macos openbsd netbsd windows  | 13 |
| [BIND DNS Server (`bind8`)][S014] | servers / core-tree; runtime prerequisites apply | servers | *-linux solaris hpux freebsd osf1 irix unixware openserver macos openbsd aix netbsd windows  | 12 |
| [DHCP Server (`dhcpd`)][S015] | servers / core-tree; runtime prerequisites apply | none declared | debian-linux freebsd osf1 redhat-linux mandrake-linux slackware-linux solaris suse-linux united-linux unixware openserver open-linux turbo-linux openbsd corel-linux cobalt-linux irix netbsd msc-linux generic-linux alpine-linux gentoo-linux hpux trustix-linux macos sol-linux coherent-linux openmamba-linux pardus-linux | 6 |
| [Dovecot IMAP/POP3 Server (`dovecot`)][S016] | servers / core-tree; runtime prerequisites apply | init | !windows | 4 |
| [Exim Mailserver (`exim`)][S017] | servers / core-tree helper; no standalone CGI surface | none declared | none declared; not proof of every platform | 2 |
| [Fetchmail Mail Retrieval (`fetchmail`)][S018] | servers / core-tree; runtime prerequisites apply | none declared | !windows | 4 |
| [Manage HTPasswd File (`htpasswd-file`)][S019] | servers / core-tree; runtime prerequisites apply | useradmin | none declared; not proof of every platform | 2 |
| [Kea DHCP Server (`kea-dhcp`)][S007] | servers / core-tree; runtime prerequisites apply | none declared | *-linux freebsd | 8 |
| [LDAP Server (`ldap-server`)][S020] | servers / core-tree; runtime prerequisites apply | ldap-client | none declared; not proof of every platform | 6 |
| [Read User Mail (`mailboxes`)][S021] | servers / core-tree; runtime prerequisites apply | none declared | !windows | 4 |
| [Minecraft Server (`minecraft`)][S022] | servers / core-tree; runtime prerequisites apply | init proc | none declared; not proof of every platform | 6 |
| [MySQL Database Server (`mysql`)][S023] | servers / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 11 |
| [Nginx Webserver (`nginx`)][S006] | servers / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 11 |
| [OpenSLP Server (`openslp`)][S024] | servers / core-tree; runtime prerequisites apply | none declared | !windows | 1 |
| [Postfix Mail Server (`postfix`)][S025] | servers / core-tree; runtime prerequisites apply | none declared | !windows | 10 |
| [PostgreSQL Database Server (`postgresql`)][S026] | servers / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 10 |
| [Procmail Mail Filter (`procmail`)][S027] | servers / core-tree; runtime prerequisites apply | none declared | !windows | 3 |
| [ProFTPD Server (`proftpd`)][S028] | servers / core-tree; runtime prerequisites apply | none declared | !windows | 7 |
| [QMail Mail Server (`qmailadmin`)][S029] | servers / core-tree; runtime prerequisites apply | none declared | !windows | 5 |
| [Samba Windows File Sharing (`samba`)][S030] | servers / core-tree; runtime prerequisites apply | none declared | solaris *-linux aix hpux freebsd osf1 irix openserver unixware openbsd macos netbsd  | 9 |
| [Squid Report Generator (`sarg`)][S031] | servers / core-tree; runtime prerequisites apply | cron | !windows | 3 |
| [Sendmail Mail Server (`sendmail`)][S032] | servers / core-tree; runtime prerequisites apply | none declared | solaris slackware-linux redhat-linux mandrake-linux suse-linux united-linux debian-linux freebsd hpux irix macos open-linux openserver unixware turbo-linux openbsd corel-linux cobalt-linux aix netbsd msc-linux osf1 generic-linux alpine-linux gentoo-linux{-r "/etc/sendmail.cf" \|\| -r "/etc/mail/sendmail.cf"} sol-linux coherent-linux | 7 |
| [SpamAssassin Mail Filter (`spam`)][S033] | servers / core-tree; runtime prerequisites apply | none declared | !windows | 4 |
| [SQLite Database Browser (`sqlite`)][S008] | servers / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 6 |
| [Squid Proxy Server (`squid`)][S034] | servers / core-tree; runtime prerequisites apply | none declared | solaris hpux redhat-linux mandrake-linux debian-linux suse-linux united-linux slackware-linux freebsd osf1 irix aix open-linux openserver unixware turbo-linux openbsd corel-linux cobalt-linux lfs-linux macos netbsd msc-linux generic-linux alpine-linux gentoo-linux trustix-linux sol-linux coherent-linux openmamba-linux pardus-linux | 9 |
| [SSH Server (`sshd`)][S035] | servers / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 6 |
| [Webalizer Logfile Analysis (`webalizer`)][S036] | servers / core-tree; runtime prerequisites apply | cron | !windows | 3 |
| [Perl Modules (`cpan`)][S037] | Tools/default / core-tree; runtime prerequisites apply | none declared | !windows | 3 |
| [Custom Commands (`custom`)][S038] | Tools/default / core-tree; runtime prerequisites apply | proc | none declared; not proof of every platform | 3 |
| [File Manager (`filemin`)][S039] | Tools/default / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 9 |
| [Protected Web Directories (`htaccess-htpasswd`)][S040] | Tools/default / core-tree; runtime prerequisites apply | useradmin apache | none declared; not proof of every platform | 3 |
| [PHP Configuration (`phpini`)][S041] | Tools/default / core-tree; runtime prerequisites apply | time | !windows | 6 |
| [Command Shell (`shell`)][S042] | Tools/default / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 1 |
| [System and Server Status (`status`)][S043] | Tools/default / core-tree; runtime prerequisites apply | servers cron mailboxes | none declared; not proof of every platform | 62 |
| [HTTP Tunnel (`tunnel`)][S044] | Tools/default / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 1 |
| [Upload and Download (`updown`)][S045] | Tools/default / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 3 |
| [Terminal (`xterm`)][S046] | Tools/default / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 1 |
| [Webmin Users (`acl`)][S047] | webmin / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 10 |
| [Backup Configuration Files (`backup-config`)][S048] | webmin / core-tree; runtime prerequisites apply | cron mailboxes | none declared; not proof of every platform | 4 |
| [Change Language and Theme (`change-user`)][S049] | webmin / core-tree; runtime prerequisites apply | acl webmin | none declared; not proof of every platform | 1 |
| [Webmin Help (`help`)][S050] | webmin / documentation-only; no backend feature | none declared | none declared; not proof of every platform | 0 |
| [Webmin Servers Index (`servers`)][S051] | webmin / core-tree; runtime prerequisites apply | mailboxes cron | none declared; not proof of every platform | 4 |
| [Usermin Configuration (`usermin`)][S052] | webmin / core-tree; runtime prerequisites apply | webmin acl | !windows | 3 |
| [Webmin Configuration (`webmin`)][S053] | webmin / core-tree; runtime prerequisites apply | cron | none declared; not proof of every platform | 14 |
| [Scheduled Webmin Functions (`webmincron`)][S054] | webmin / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 2 |
| [Webmin Actions Log (`webminlog`)][S055] | webmin / core-tree; runtime prerequisites apply | none declared | none declared; not proof of every platform | 4 |
| [Bacula Backup System (`bacula-backup`)][S056] | system / core-tree; runtime prerequisites apply | proc cron 1.250 | none declared; not proof of every platform | 15 |
| [iSCSI Server (`iscsi-server`)][S057] | hardware / core-tree; runtime prerequisites apply | fdisk lvm raid init | *-linux freebsd | 4 |
| [iSCSI Target (`iscsi-target`)][S058] | hardware / core-tree; runtime prerequisites apply | fdisk lvm raid init | *-linux | 4 |
| [iSCSI TGTd (`iscsi-tgtd`)][S059] | hardware / core-tree; runtime prerequisites apply | fdisk lvm raid init | *-linux | 3 |
| [Printer Administration (`lpadmin`)][S060] | hardware / core-tree; runtime prerequisites apply | none declared | solaris coherent-linux redhat-linux mandrake-linux slackware-linux suse-linux united-linux debian-linux freebsd hpux unixware macos open-linux turbo-linux openbsd corel-linux irix netbsd msc-linux generic-linux alpine-linux gentoo-linux trustix-linux openmamba-linux aix pardus-linux | 7 |
| [NIS Client and Server (`nis`)][S061] | net / core-tree; runtime prerequisites apply | inetd useradmin | redhat-linux mandrake-linux open-linux debian-linux suse-linux united-linux solaris msc-linux trustix-linux coherent-linux openmamba-linux aix | 7 |
| [PPTP VPN Server (`pptp-server`)][S062] | net / core-tree; runtime prerequisites apply | proc net pptp-client | *-linux freebsd | 4 |
| [SSL Tunnels (`stunnel`)][S063] | net / core-tree; runtime prerequisites apply | none declared | !windows | 3 |

### Version and dependency evidence

The module metadata versions **1.4 (htpasswd-file), 1.9 (minecraft), and 2.40 (nginx)** are module versions. They are not installed daemon versions. Other modules use the containing Webmin release unless separate runtime evidence reports an application version. Client and server versions must remain separate fields for MySQL/MariaDB and PostgreSQL.

| Module family | What source actually reports or requires |
| --- | --- |
| Apache Webserver | Apache version/modules detected; support depends on loaded module and installed version. [manifest][S013] |
| BIND DNS Server |  [manifest][S014] |
| DHCP Server |  [manifest][S015] |
| Dovecot IMAP/POP3 Server |  [manifest][S016] |
| Exim Mailserver | No daemon version display or full admin UI found in this helper surface. [manifest][S017] |
| Fetchmail Mail Retrieval |  [manifest][S018] |
| Manage HTPasswd File | Module metadata version 1.4; MD5 helper support is checked; no daemon version applies. [manifest][S019] |
| Kea DHCP Server |  [manifest][S007] |
| LDAP Server |  [manifest][S020] |
| Read User Mail | P2 [manifest][S021] |
| Minecraft Server | Module metadata version 1.9; Java command and installed server versions are configurable. [manifest][S022] |
| MySQL Database Server |  [manifest][S023] |
| Nginx Webserver |  [manifest][S006] |
| OpenSLP Server | index.cgi runs slpd -v; executable/config existence checked. [manifest][S024] |
| Postfix Mail Server |  [manifest][S025] |
| PostgreSQL Database Server |  [manifest][S026] |
| Procmail Mail Filter | P2 [manifest][S027] |
| ProFTPD Server |  [manifest][S028] |
| QMail Mail Server | qmail directory/process checks; no numeric daemon version display established in inspected UI. [manifest][S029] |
| Samba Windows File Sharing |  [manifest][S030] |
| Squid Report Generator | get_sarg_version calls sarg -v; cron dependency. [manifest][S031] |
| Sendmail Mail Server |  [manifest][S032] |
| SpamAssassin Mail Filter |  [manifest][S033] |
| SQLite Database Browser | SQLite library and DBD::SQLite versions are reported; restricted-path secure open requires SQLite 3.39; capability tests accept backported sqlite_limit. [manifest][S008] |
| Squid Proxy Server |  [manifest][S034] |
| SSH Server |  [manifest][S035] |
| Webalizer Logfile Analysis | P2 [manifest][S036] |
| Bacula Backup System | get_bacula_version from daemon help/console; source selects bareos prefix when bareos-dir exists. Module depends on proc/cron and Webmin >=1.250. [manifest][S056] |
| iSCSI Server | P2 [manifest][S057] |
| iSCSI Target | P2 [manifest][S058] |
| iSCSI TGTd | Linux-only manifest; tgtadm checked, tgtd process found; not a LIO implementation. [manifest][S059] |
| Printer Administration |  [manifest][S060] |
| NIS Client and Server | P2 [manifest][S061] |
| PPTP VPN Server | P2 [manifest][S062] |
| SSL Tunnels |  [manifest][S063] |
| Perl Modules | P2 [manifest][S037] |
| PHP Configuration |  [manifest][S041] |

Every runtime collector should return `unknown`, `not_installed`, `permission_denied`, `unsupported_version`, or `partial` with provenance. It must not invent a numeric version from a package name, assume a client version equals a server version, or run a daemon solely to make inventory appear complete.

## Granular feature and action catalogue

**View** means an explicit read of configuration, metadata, or permitted content. **Observe** means a status/probe/refresh or scheduled monitor in the reference. It does not claim Webmin provides native event streaming. **Configure** means persisted application/policy edits. **Mutate** means a run, lifecycle, transfer, apply, restore, destructive operation, or other effect. Configure is also a write and needs authorization; this separation describes operator intent, not risk level.

The JSONL records retain all four operation lists, precise sources, native facilities, privilege, current gap, proposed owner, safety, performance, priority, and confidence. Proposed native facilities are designs, not existing Broker APIs. Where a reference permits raw SQL, shell, arbitrary files, hooks, or program arguments, the row records the reference faithfully but explicitly narrows the proposed design to named typed actions—not a hidden escape hatch.

### Servers: web, DNS, DHCP, mail, data, sharing, and service configuration

#### Apache Webserver (`apache`)

**Reference implementation:** httpd.conf and recursive includes; per-module Perl directive handlers; PID files; httpd syntax test and service commands. [manifest][S013] [pinned official documentation][S009]

**Native proposal:** Lossless bounded config AST; process/listener/service identity joins; local logs; optional configured mod_status endpoint; fixed argv syntax validator, then typed service reload.

**Privilege:** Readable configuration and logs for discovery; root or narrowly delegated service/config authority for changes.

**Safety:** Directive changes can execute code or expose files. Restrict config scopes, upstream destinations, document roots and module loading. Never read private keys into inventory.

**Performance:** Cache include graph by file identity and digest; parse changed files only; bound virtual-host and log pages.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0001` Instance version, modules and config provenance | server root; loaded and configured modules; include files | daemon status and PID | — | — | P0 [S064][S064] [S065][S065] [S064][S064] |
| `WM.APP.0002` Virtual hosts and named listeners | virtual host addresses; ports; server names; document roots | — | create virtual host; clone host directives; edit host details; delete host | — | P1 [S066][S066] [S067][S067] [S068][S068] |
| `WM.APP.0003` Directory, Files, Location and htaccess scopes | scope inheritance; per-directory rules | — | create scope; edit scope; delete scope; edit permitted .htaccess | — | P1 [S069][S069] [S070][S070] [S071][S071] |
| `WM.APP.0004` HTTP routing and content mappings | aliases; redirects; MIME types; directory index settings | — | edit aliases; edit redirects; edit MIME types; edit directory indexes | — | P1 [S072][S072] [S073][S073] [S074][S074] |
| `WM.APP.0005` HTTP authentication and authorization | realms; user names; group membership; allow/deny rules | — | set auth method; set path grants; create auth group | — | P1 [S075][S075] [S076][S076] [S077][S077] |
| `WM.APP.0006` Password-file user administration | user metadata | — | create user; set password; change group membership; delete user | — | P1 [S078][S078] [S079][S079] |
| `WM.APP.0007` TLS and HTTP2 policy | certificate references; TLS policy; HTTP2 directives | — | set certificate refs; set protocols/ciphers; set HTTP2 policy | — | P1 [S080][S080] [S081][S081] |
| `WM.APP.0008` Proxy, balancer, cache and rewrite policy | proxy destinations; balancer members; cache rules; rewrite rules | — | set proxy route; set balancer member; set cache policy; set rewrite rule | — | P1 [S082][S082] [S083][S083] [S084][S084] [S085][S085] |
| `WM.APP.0009` Workers, resource limits and executable content | MPM options; CGI/FCGI options; environment directives | — | set workers/timeouts; set CGI/FCGI routing; set environment mapping | — | P2 [S086][S086] [S087][S087] [S088][S088] [S089][S089] |
| `WM.APP.0010` Log destinations and status handler configuration | access/error log destinations; status/info handler config | — | set log format/path; set status handler access | — | P1 [S090][S090] [S091][S091] [S092][S092] |
| `WM.APP.0011` Syntax validation and lifecycle apply | validation result | running state | — | start; stop; apply graceful reload; test proposed configuration | P0 [S093][S093] [S094][S094] [S095][S095] [S064][S064] |
| `WM.APP.0012` Module config backup and restore | backup file membership | — | — | backup config; restore config; reload after restore | P1 [S096][S096] |
| `WM.APP.0353` Version-scoped embedded PHP directives | php_value/php_flag/admin variants; handler metadata | — | set PHP directive values/flags per permitted virtual/directory/htaccess scope | — | P2 [S097][S097] |

#### BIND DNS Server (`bind8`)

**Reference implementation:** Bounded named/zone ASTs; DNS wire queries; DNSSEC public-key metadata; versioned typed control action; encrypted scoped TSIG references. [manifest][S014] [pinned official documentation][S098]

**Native proposal:** Read named/zone files or explicit query authority; named owner/root for files, control socket/key authority for reload and signing.

**Privilege:** Parse zones on demand; page RRsets; cache by serial plus file digest; bound AXFR and DNS responses.

**Safety:** named -v detects BIND; source gates DNS-over-TLS at 9.17. Features vary by BIND version and optional DNSSEC toolchain.

**Performance:** TSIG and signing keys are secrets. Separate primary data, secondary state and remote Webmin replication. Validate views and serial transitions before apply..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0024` BIND instance, version and zone inventory | version; chroot; primary/secondary/hint/forward/stub zones; views | named running state | — | — | P0 [S099][S099] [S100][S100] [S099][S099] |
| `WM.APP.0025` Authoritative and forwarding zone lifecycle | zone file; type; upstream servers | — | create primary zone; create secondary zone; create forward/stub/hint zone; convert zone type; delete zone | — | P1 [S101][S101] [S102][S102] [S103][S103] [S104][S104] [S105][S105] |
| `WM.APP.0026` DNS resource records and SOA | RRsets; SOA timers; serial; TTL; A/AAAA/NS/CNAME/ALIAS/MX/HINFO/TXT/SPF/DMARC/WKS/RP/PTR/LOC/SRV/KEY/TLSA/SSHFP/CAA/NAPTR/NSEC3PARAM forms, gated by config | — | create record; edit record; delete selected records; set SOA/TTL; edit generated record ranges | — | P1 [S106][S106] [S107][S107] [S108][S108] [S109][S109] [S110][S110] |
| `WM.APP.0027` DNS views, delegations and access lists | view matching; delegations; ACL names | — | create/edit/delete view; set delegation; set ACL definitions | — | P1 [S111][S111] [S112][S112] [S113][S113] [S114][S114] [S115][S115] |
| `WM.APP.0028` Resolver, network, forwarding and logging policy | interfaces; forwarders; query/transfer controls; logging channels | — | set listen/forwarding policy; set access rules; set log channels | — | P1 [S116][S116] [S117][S117] [S118][S118] [S119][S119] |
| `WM.APP.0029` DNSSEC keys, signing and trust | public key identifiers; trust anchors; signing state | — | configure DNSSEC tools; set trusted keys; set zone signing policy | sign zone; enable/disable zone key; enable/disable DNSSEC automation | P2 [S120][S120] [S121][S121] [S122][S122] [S123][S123] |
| `WM.APP.0030` Control channels, TSIG and DNS-over-TLS | control endpoints; TSIG key names; TLS profile refs | — | set rndc/control endpoint; set TSIG secret reference; set TLS profile | — | P1 [S124][S124] [S125][S125] [S126][S126] [S127][S127] |
| `WM.APP.0031` Zone and full configuration validation | zone warnings/errors; config errors | — | — | check zone; check named config | P0 [S128][S128] [S099][S099] |
| `WM.APP.0032` Daemon and dynamic-zone actions | current daemon/zone state | — | — | start; stop; reload named; reload zone; freeze zone; unfreeze zone | P1 [S129][S129] [S130][S130] [S131][S131] [S132][S132] [S133][S133] |
| `WM.APP.0033` Peer secondary administration | registered slave Webmin peers; linked zones | — | set peer mapping | create/delete secondary on peer; apply on peer | P2 [S134][S134] [S099][S099] |
| `WM.APP.0034` Zone diagnostics and address allocation aids | free-address candidates; whois lookup results | — | — | run scoped address probe; run explicit whois lookup | P2 [S135][S135] [S136][S136] |
| `WM.APP.0035` Configuration and zone backup restore | config/include/master/hint zone membership | — | — | backup; restore; reload restored named data | P1 [S137][S137] |

#### DHCP Server (`dhcpd`)

**Reference implementation:** Bounded ISC DHCP AST and lease-log replay; interface/subnet joins; fixed validator; typed service control. [manifest][S015] [pinned official documentation][S138]

**Native proposal:** Lease/config read permission; root or DHCP-owner authority for changes.

**Privilege:** Replay append-only leases incrementally; detect rotation/truncation; aggregate pool counts once per generation.

**Safety:** get_dhcpd_version detects local daemon; module is ISC DHCP, not Kea.

**Performance:** Deleting lease history and restarting can disrupt clients or cause address reuse. Do not equate deleting a file entry with client revocation..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0036` ISC DHCP instance and address topology | config includes; daemon version; subnets; shared networks | daemon running state | — | — | P0 [S139][S139] [S140][S140] |
| `WM.APP.0037` Subnets, shared networks, pools and groups | CIDR/ranges; membership; scope options | — | create/edit/delete subnet; create/edit/delete shared network; create/edit/delete pool; create/edit/delete group | — | P1 [S141][S141] [S142][S142] [S143][S143] [S144][S144] [S145][S145] |
| `WM.APP.0038` Host reservations and inherited client options | MAC/client identifiers; fixed addresses; boot/DNS/router options | — | create/edit/delete host; set global and scoped options | — | P1 [S146][S146] [S147][S147] [S148][S148] |
| `WM.APP.0039` Interfaces, DDNS zones and TSIG configuration | interfaces; DDNS zones; key names | — | set interfaces; set DDNS zones; set key references | — | P1 [S149][S149] [S150][S150] [S151][S151] |
| `WM.APP.0040` Lease inspection and destructive history edits | active/expired leases; client/address mappings | lease state on refresh | — | delete selected lease history and restart | P1 [S152][S152] [S153][S153] |
| `WM.APP.0041` Config lifecycle, backup and restore | configured files; backup membership | daemon status | — | start; stop; restart; backup config; restore config | P1 [S154][S154] [S155][S155] [S156][S156] [S157][S157] |

#### Dovecot IMAP/POP3 Server (`dovecot`)

**Reference implementation:** Typed read-only config graph and protocol health checks; explicit service apply; secure certificate references. [manifest][S016] [pinned official documentation][S158]

**Native proposal:** Read selected config/logs; Dovecot owner/root and service authority for writes.

**Privilege:** Cache includes; separate health request from mailbox content; bound protocol response.

**Safety:** get_dovecot_version calls configured daemon; UI shows version and gates options.

**Performance:** Mailbox settings and authentication can leak credentials or break mail delivery. Version-gate syntax, especially major Dovecot schema changes..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0050` Dovecot version, config and service state | version; config includes; boot setting | daemon state | — | — | P0 [S159][S159] [S160][S160] |
| `WM.APP.0051` IMAP/POP listeners and login policy | enabled protocols; interfaces; auth settings | — | set listeners; set login/auth options | — | P1 [S161][S161] [S162][S162] |
| `WM.APP.0052` Mailbox storage and TLS references | mail location; mail ownership options; certificate refs | — | set mailbox options; set TLS policy/certificate refs | — | P1 [S163][S163] [S164][S164] |
| `WM.APP.0053` Config apply, boot and backup restore | configured file set | — | — | apply; start; stop; set boot policy; backup config; restore config | P1 [S165][S165] [S166][S166] [S167][S167] [S168][S168] [S169][S169] |

#### Exim Mailserver (`exim`)

**Reference implementation:** Bundled helper library with Exim alias/domain file functions and install_check; no CGI administration entrypoints in pinned directory. [manifest][S017]

**Native proposal:** Read configured Exim instance/config ownership only as separate provider proposal; typed domain/alias edits require actual Exim provider grammar.

**Privilege:** Config read permission; mail owner/root for edits.

**Safety:** This core-tree helper is not evidence of a complete Exim administration module. Do not attribute external Exim modules or Virtualmin workflows to it.

**Performance:** No directory-wide mail scan; use configured aliases and bounded metadata.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0054` Bundled Exim integration helper presence | configured Exim directory; mailbox path convention | — | — | — | P2 [S005][S005] [S004][S004] |
| `WM.APP.0055` Exim helper alias and domain file operations | alias/domain file mappings | — | create alias; modify alias; delete alias; add/remove local domain files | — | P2 [S004][S004] |

#### Fetchmail Mail Retrieval (`fetchmail`)

**Reference implementation:** Lossless fetchmail config AST; typed account and schedule metadata; explicit bounded retrieval job with credential handles. [manifest][S018] [pinned official documentation][S170]

**Native proposal:** User config owner; root for global daemon/cron changes.

**Privilege:** Read only named configs; avoid polling every Unix home; bounded one-shot jobs.

**Safety:** get_fetchmail_version parses configured binary version.

**Performance:** Passwords and downloaded mail are secrets. Retrieval sends credentials and changes mail state; never run as passive discovery..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0056` Fetchmail version, users and retrieval accounts | version; declared config; server/protocol/user metadata | daemon status | — | — | P1 [S171][S171] [S172][S172] |
| `WM.APP.0057` Retrieval account and global option configuration | poll/skip settings; mail routing; global options | — | add/edit/delete poll server; set user retrieval options; set global options | — | P1 [S173][S173] [S174][S174] [S175][S175] |
| `WM.APP.0058` Explicit retrieval and daemon lifecycle | retrieval result | fetch daemon state | — | check/fetch mail now; start daemon; stop daemon | P1 [S176][S176] [S177][S177] [S178][S178] |
| `WM.APP.0059` Retrieval scheduling and config backup | cron schedule; config backup scope | — | create/edit/delete retrieval schedule | backup config; restore config | P1 [S179][S179] [S180][S180] |

#### Manage HTPasswd File (`htpasswd-file`)

**Reference implementation:** Configured htpasswd file; useradmin password hashing helpers; optional Unix account synchronization. [manifest][S019]

**Native proposal:** Typed password-entry metadata and password-set action with allowed-root file handle; OS crypt facilities where suitable.

**Privilege:** File owner; useradmin synchronization is separate identity authority.

**Safety:** Password reset is write-only; no hash export. Sync can propagate Unix identity changes unexpectedly.

**Performance:** Never expose password hashes; read usernames and enabled state only; one atomic edit.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0060` Password-file account metadata and write-only passwords | user names; configured password file | — | create account; reset password; delete account | — | P1 [S181][S181] [S182][S182] |
| `WM.APP.0061` Unix account synchronization policy | sync create/modify/delete flags | — | set account sync rules | — | P1 [S183][S183] |

#### Kea DHCP Server (`kea-dhcp`)

**Reference implementation:** Bounded comment-preserving JSON AST; memfile CSV replay; systemd D-Bus and native journal reader on Linux; optional explicit Kea control-socket protocol adapter. [manifest][S007] [pinned official documentation][S184]

**Native proposal:** Read config/leases; runtime ACL separate from config; service and config ownership for changes.

**Privilege:** Share one lease replay across active, pool and summary views; bounded include depth, bytes and log windows.

**Safety:** Source does not expose a general Kea version readout in runtime UI; components, executables, config and unit names are configurable.

**Performance:** SQL lease backends do not gain memfile visibility. Keep Control Agent passwords and TSIG secret references separate. Structured Webmin saves remove comments..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0042` Kea component and service capability discovery | DHCP4; DHCP6; D2; Control Agent paths; unit names; config files | component active/failed/skipped state | — | — | P0 [S185][S185] [S186][S186] |
| `WM.APP.0043` DHCP4/6 global interfaces and lease backend | listening interfaces; control socket; backend kind; timers; logger metadata | — | set interfaces; set timers; set backend connection refs; set logger options | — | P1 [S187][S187] [S188][S188] |
| `WM.APP.0044` DHCP4/6 shared networks and subnets | subnet ID; CIDR; scope membership | — | create/edit/delete shared network; create/edit/delete subnet | — | P1 [S189][S189] [S190][S190] [S191][S191] |
| `WM.APP.0045` Address pools, prefix delegation and reservations | pool ranges; PD pools; reservation identifiers; fixed addresses/prefixes | — | set address pools; set PD pools; set reservations | — | P1 [S190][S190] [S186][S186] |
| `WM.APP.0046` Standard and vendor DHCP options | effective option scopes; numeric/vendor option data | — | set global/shared/subnet options; set uncommon option data | — | P1 [S188][S188] [S189][S189] [S190][S190] |
| `WM.APP.0047` DHCP-DDNS sender, D2 listener and DNS domains | sender/listener match; forward/reverse domains; DNS servers; TSIG names | — | set sender; set D2 listener; set update domains; set TSIG refs | — | P1 [S192][S192] [S193][S193] |
| `WM.APP.0048` Runtime memfile leases, counts and recent logs | active leases; per-subnet active count; CSV counters; recent unit logs | refresh runtime state | — | — | P0 [S194][S194] [S186][S186] |
| `WM.APP.0049` Validated config apply and backup restore | parse/validator errors; config/include backup membership | — | — | validate config; start components; stop components; restart components; backup config; restore config | P1 [S195][S195] [S196][S196] [S197][S197] [S198][S198] [S199][S199] |

#### LDAP Server (`ldap-server`)

**Reference implementation:** LDAPv3 over verified TLS/ldapi with bounded search; schema-aware typed modify/add/delete/modDN; local config AST; explicit service apply. [manifest][S020] [pinned official documentation][S200]

**Native proposal:** Bind DN rights for directory data; config/schema/service authority separately; read privilege is attribute-scoped.

**Privilege:** LDAP paged searches with server size/time limits; lazy schema reads; never subtree-dump by default.

**Safety:** get_ldap_server_version; ldap-client module dependency; local config/service controls are unavailable for remote-only mode.

**Performance:** DN/filter escaping differs. Hide credentials, password hashes and private attributes. Schema/ACL ordering changes can lock out administrators..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0062` LDAP local versus remote instance discovery | root DN; configured endpoint; schema/config paths; slapd version | local daemon state | — | — | P0 [S201][S201] [S202][S202] |
| `WM.APP.0063` LDAP object and attribute browsing | bounded child DNs; permitted attributes; object classes | — | — | — | P1 [S203][S203] [S202][S202] |
| `WM.APP.0064` LDAP typed entry mutations and LDIF import | proposed entry diff | — | add object; modify attributes; delete attribute; delete object; rename DN; import approved LDIF | — | P1 [S204][S204] [S205][S205] [S206][S206] [S207][S207] [S208][S208] |
| `WM.APP.0065` OpenLDAP database and TLS configuration | database root/admin metadata; cache options; certificate refs | — | set database config; set admin credential ref; set TLS refs | — | P1 [S209][S209] [S210][S210] |
| `WM.APP.0066` LDAP schema and ordered access controls | schema classes/attributes; ACL order | — | enable/disable schema; reorder schema; edit schema; create/edit/delete/reorder ACL | — | P1 [S211][S211] [S212][S212] [S213][S213] [S214][S214] [S215][S215] |
| `WM.APP.0067` LDAP lifecycle and config backup restore | local config file membership | — | — | start; stop; apply; set boot policy; backup config; restore config | P1 [S216][S216] [S217][S217] [S218][S218] [S219][S219] [S220][S220] |

#### Read User Mail (`mailboxes`)

**Reference implementation:** Explicit mailbox capability with header pages, MIME-safe bounded attachment reads, typed send/delete; not default host telemetry. [manifest][S021] [pinned official documentation][S221]

**Native proposal:** Mailbox owner or explicit mail-content delegation; send authority separate.

**Privilege:** Header-first pages; seek/index bounded files; size-limit MIME nesting and decoded attachments.

**Safety:** Not a daemon/version surface; uses local mailbox formats and selected transport.

**Performance:** Mail bodies, addresses and attachments are private. Never grant mail content through general service-observe permission..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0068` Mailbox listing and header search | folders; message headers; search results | — | — | — | P1 [S222][S222] [S223][S223] |
| `WM.APP.0069` Private message body and attachment access | MIME body; selected attachment bytes | — | — | — | P2 [S224][S224] [S225][S225] [S226][S226] |
| `WM.APP.0070` Mail composition and reply | draft fields | — | set recipients/attachments | send message; reply/forward message | P2 [S227][S227] [S228][S228] |
| `WM.APP.0071` Mailbox message deletion | selected message identifiers | — | — | delete selected messages; delete all permitted messages | P2 [S229][S229] [S230][S230] |

#### Minecraft Server (`minecraft`)

**Reference implementation:** Java server JAR/version files, server.properties, ops/whitelist files, worlds, log-derived clients/playtime, FIFO console and backup jobs. [manifest][S022]

**Native proposal:** Typed game instance config; scoped world artifact jobs; process identity; protocol health; allowlisted game actions rather than raw console.

**Privilege:** Game user for reads/writes; separate install/download/backup/service authority.

**Safety:** Console can change world data; downloads execute new code; JARs and world archives are untrusted. Do not expose arbitrary game/server shell commands.

**Performance:** Bound logs and client history; enumerate only configured worlds; stream backups with byte caps.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0072` Game server, Java and installed version discovery | server instance path; installed JAR versions; current version; worlds | game process state | — | — | P2 [S231][S231] [S232][S232] [S233][S233] |
| `WM.APP.0073` Server properties and player access policy | server properties; ops; whitelist/banned player metadata | — | edit server.properties; set whitelist/ops/bans | — | P2 [S234][S234] [S235][S235] |
| `WM.APP.0074` Player sessions, playtime and logs | connections; player history; playtime totals; recent logs | refresh game state | — | — | P2 [S236][S236] [S237][S237] [S238][S238] |
| `WM.APP.0075` World lifecycle and backups | world metadata; backup settings | — | create/edit world; set backup policy | switch world; configure world backup workflow | P2 [S239][S239] [S240][S240] [S241][S241] |
| `WM.APP.0076` Server lifecycle and console commands | console output; startup state | — | — | start; stop; restart; set boot policy; run game command | P2 [S242][S242] [S243][S243] [S244][S244] [S245][S245] [S246][S246] |
| `WM.APP.0077` Game server version installation and switching | available/installed version records | — | — | download server JAR; add version; switch version | P2 [S247][S247] [S248][S248] [S249][S249] |

#### MySQL Database Server (`mysql`)

**Reference implementation:** MySQL/MariaDB native protocol driver with context cancellation; fixed metadata queries; prepared row actions; typed schema/role operations; explicit version-matched dump job. [manifest][S023] [pinned official documentation][S250]

**Native proposal:** Database account grants per object; database admin, config owner and OS service authority remain distinct.

**Privilege:** Reuse small credential-scoped connection pools; keyset pages and server-side filters; cap rows/bytes/time.

**Safety:** Local client version and remote server version/variant are distinct. Source recognizes MariaDB and switches DBI driver preference.

**Performance:** Do not treat SELECT prefix as read-only. Block file/UDF/plugin/system-table escape paths through typed APIs and least-privilege credentials. Backups contain secrets..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0078` MySQL and MariaDB identity and connection health | client version; server version/variant; connection endpoint; config files | database login/running result | — | — | P0 [S251][S251] [S252][S252] |
| `WM.APP.0079` Database discovery and creation | database names; character sets; collations | — | create database; set database properties; drop selected database | — | P1 [S253][S253] [S254][S254] [S255][S255] [S256][S256] |
| `WM.APP.0080` Table, view, column and index schemas | table/view definitions; columns; indexes; field types | — | create/drop table; add/edit/delete column; create/drop index; create/edit view | — | P1 [S257][S257] [S258][S258] [S259][S259] [S260][S260] [S261][S261] |
| `WM.APP.0081` Table row browse, search and CSV export | paged rows; search results; CSV data | — | — | — | P1 [S262][S262] [S263][S263] [S264][S264] |
| `WM.APP.0082` Typed row insert, update and deletion | selected row identity; proposed row diff | — | insert row; update row; delete selected rows | — | P1 [S265][S265] [S266][S266] [S267][S267] |
| `WM.APP.0083` SQL query and file execution | query result columns; bounded displayed result | — | — | execute SQL; execute SQL file | P2 [S268][S268] [S269][S269] |
| `WM.APP.0084` Database users and scoped grants | database users; host scope; database/table/column grants | — | create/edit/delete user; set credential; grant/revoke database/table/column privileges | — | P1 [S270][S270] [S271][S271] [S272][S272] [S273][S273] [S274][S274] |
| `WM.APP.0085` Runtime variables and connections | server variables; process list | connection activity | — | set mutable server variable; kill selected database connection | P1 [S275][S275] [S276][S276] [S277][S277] [S278][S278] |
| `WM.APP.0086` Binary-log metadata and retention controls | binary log names/sizes; current file/position | — | set binlog policy | flush binary logs; purge selected binary logs | P1 [S279][S279] [S280][S280] [S281][S281] [S282][S282] |
| `WM.APP.0087` Logical data backup, scheduling and restore import | backup scope; format; destination; schedule | — | set backup schedule | dump database/tables; download dump; import CSV/SQL; restore through SQL execution | P1 [S283][S283] [S284][S284] [S285][S285] [S286][S286] [S269][S269] |
| `WM.APP.0088` Daemon configuration, TLS and lifecycle | my.cnf includes; TLS refs; service state | — | set daemon config; set TLS refs | start; stop; restart; backup/restore config only | P1 [S287][S287] [S288][S288] [S289][S289] [S290][S290] [S291][S291] [S292][S292] |

#### Nginx Webserver (`nginx`)

**Reference implementation:** Lossless Nginx AST; include ownership graph; native service identity; typed validate/apply; optional explicitly configured status endpoint. [manifest][S006] [pinned official documentation][S293]

**Native proposal:** Config/log read permission; config owner and service-control authority for changes.

**Privilege:** One parse per config generation; share server/location nodes across consumers.

**Safety:** Module metadata version 2.40; daemon version from nginx -v and compile modules from -V.

**Performance:** Do not mutate Virtualmin-owned server blocks without ownership handoff. Avoid killall and raw config commands..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0013` Instance version, modules and include provenance | Nginx version; compiled modules; config files | daemon PID/status | — | — | P0 [S294][S294] [S295][S295] [S294][S294] |
| `WM.APP.0014` Server blocks and enabled-site ownership | server blocks; listeners; names; roots; proxy targets; enabled link state | — | create server block; edit server block; enable/disable manageable file; delete server block | — | P1 [S296][S296] [S297][S297] |
| `WM.APP.0015` Location matching and scoped routing | location match type; location inheritance | — | create location; edit location; delete location | — | P1 [S298][S298] [S299][S299] |
| `WM.APP.0016` HTTP document and MIME behavior | root; index; MIME maps | — | set global/server/location document options; set MIME map | — | P1 [S300][S300] [S301][S301] [S302][S302] [S303][S303] |
| `WM.APP.0017` TLS, SNI listener and HTTP2 settings | certificate/key references; SSL mode; listen HTTP2 flag | — | set SSL references; set protocol/cipher policy; set listener options | — | P1 [S304][S304] [S296][S296] |
| `WM.APP.0018` FastCGI and reverse proxy backends | backend URL/socket; headers; buffers | — | set FastCGI parameters; set upstream URL; set forwarding headers/buffers | — | P1 [S305][S305] [S306][S306] [S307][S307] [S308][S308] |
| `WM.APP.0019` Allow/deny and Basic-auth users | CIDR rules; realm; password-file user metadata | — | set access rules; set realm; create/disable/delete password user | — | P1 [S309][S309] [S310][S310] [S311][S311] |
| `WM.APP.0020` Compression, SSI and rewrite rules | gzip; SSI; rewrite directives | — | set compression; set SSI; create/edit/delete rewrite rules | — | P1 [S312][S312] [S313][S313] [S314][S314] [S315][S315] |
| `WM.APP.0021` Global workers, network and logging | workers; process identity; network limits; log formats/paths | — | set worker/network limits; set log formats/paths | — | P1 [S316][S316] [S317][S317] [S318][S318] [S319][S319] |
| `WM.APP.0022` Syntax validation and lifecycle apply | test result; changed-versus-applied marker | running state | — | test configuration; start; stop; apply configured reload/restart | P0 [S294][S294] [S320][S320] [S321][S321] [S322][S322] |
| `WM.APP.0023` Configuration backup and restore | included file list | — | — | backup configuration; restore configuration; apply restored configuration | P1 [S323][S323] |

#### OpenSLP Server (`openslp`)

**Reference implementation:** slpd.conf, slpd PID and -v; service-agent/directory-agent, network and log configuration. [manifest][S024]

**Native proposal:** Read bounded SLP config and socket/service metadata; optional scoped SLP protocol query; typed daemon config.

**Privilege:** Config owner/root for writes and service authority.

**Safety:** SLP advertises network services; avoid widening multicast reach or binding public interfaces by default.

**Performance:** No unsolicited multicast discovery; bounded declared-target probes.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0089` OpenSLP instance and network/service-agent options | daemon version; PID; DA/SA options; network options | slpd status | set agent/directory-server options; set network options; set log options | start; stop | P2 [S324][S324] [S325][S325] [S326][S326] [S327][S327] [S328][S328] [S329][S329] [S330][S330] |

#### Postfix Mail Server (`postfix`)

**Reference implementation:** Lossless map/config AST; package/process/service joins; bounded queue adapter with versioned machine output if available; fixed-argv typed check/reload and queue actions. [manifest][S025] [pinned official documentation][S331]

**Native proposal:** Mail group/owner for selected logs/queue metadata; root/Postfix authority for config and queue writes.

**Privilege:** Queue summaries before bodies; page by queue generation/ID; incremental logs; avoid reindexing all maps.

**Safety:** postfix_version comes from Postfix configuration query; queue actions are version-gated; requires corresponding Postfix utilities.

**Performance:** Queue IDs are ephemeral. Delete and flush are not safely retryable; hold/release differ. Hide SMTP/SASL credentials and message bodies..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0090` Postfix instance and configuration provenance | version; main.cf/master.cf; maps and index status | Postfix running state | — | — | P0 [S332][S332] [S333][S333] |
| `WM.APP.0091` Mail identity, delivery and address rewriting | hostname/domains; origin/destination; local delivery options; masquerading | — | set identity/delivery options; set address rewriting | — | P1 [S334][S334] [S335][S335] [S336][S336] [S337][S337] |
| `WM.APP.0092` Aliases, canonical, virtual, relocated and transport maps | alias/map entries; lookup table types | — | add/edit/delete alias; add/edit/delete canonical/virtual/relocated/transport mappings | rebuild map indexes | P1 [S338][S338] [S339][S339] [S340][S340] [S341][S341] [S333][S333] |
| `WM.APP.0093` SMTP server, SASL and access controls | smtpd limits; relay restrictions; SASL mechanism metadata; access maps | — | set relay/auth restrictions; set access rules; set SASL credential refs | — | P1 [S342][S342] [S343][S343] [S344][S344] [S345][S345] |
| `WM.APP.0094` SMTP client, SNI and sender-dependent transport | outbound relay; TLS/SNI maps; sender-dependent settings | — | set client routing; set SNI mapping; set dependent transport settings | — | P1 [S346][S346] [S347][S347] [S348][S348] |
| `WM.APP.0095` Resources, delivery rates and content checks | resource limits; rate settings; header/body checks | — | set limits/rates; set header/body checks | — | P1 [S349][S349] [S350][S350] [S351][S351] [S352][S352] |
| `WM.APP.0096` Master service definitions | master.cf services; process limits; chroot/user metadata | — | create/edit/delete typed master service | — | P1 [S353][S353] [S354][S354] |
| `WM.APP.0097` Queue summary, search and private message inspection | queue IDs; sender/recipient/age/reason; selected message/attachments | queue state on refresh | — | — | P1 [S355][S355] [S356][S356] [S357][S357] [S358][S358] |
| `WM.APP.0098` Queue hold, release, requeue, flush and delete | selected queue ID and state | — | — | hold selected; release held; requeue selected; flush queue; delete selected/all | P1 [S359][S359] [S360][S360] |
| `WM.APP.0099` Configuration check, reload, lifecycle and backup | validation errors; config backup file set | — | — | check Postfix; reload; start; stop; backup config; restore config | P0 [S361][S361] [S362][S362] [S363][S363] [S364][S364] [S333][S333] |

#### PostgreSQL Database Server (`postgresql`)

**Reference implementation:** PostgreSQL native protocol with fixed catalogue queries, prepared data operations, least-privilege roles and context-aware cancellation; explicit dump/restore artifact jobs. [manifest][S026] [pinned official documentation][S365]

**Native proposal:** Database role grants; config files and OS service permissions separately.

**Privilege:** Small credential-scoped pools; keyset/cursor fetch, row/byte/time budgets; no full-table count for every page.

**Safety:** Server version preferred; client -V is fallback evidence only. Supports remote database versus local process distinctions.

**Performance:** RLS and grants must remain effective. Separate query cancel from session terminate. Restore may execute privileged SQL; isolate target and require backup provenance..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0100` PostgreSQL identity, endpoints and health | server version; client fallback version; configured endpoint; database list | login/availability status | — | — | P0 [S366][S366] [S367][S367] |
| `WM.APP.0101` Databases, schemas and ownership | database names; schemas; encoding/owners | — | create database; set database properties; drop selected database | — | P1 [S368][S368] [S369][S369] [S370][S370] [S366][S366] |
| `WM.APP.0102` Tables, columns, indexes, views and sequences | schema objects; field types; indexes; view/sequence definitions | — | create/drop table; add/edit/drop column; set index; create/edit view; edit sequence | — | P1 [S371][S371] [S372][S372] [S373][S373] [S374][S374] [S375][S375] [S376][S376] |
| `WM.APP.0103` Table rows, filters and CSV export | paged table rows; search results; CSV | — | — | — | P1 [S377][S377] [S378][S378] [S379][S379] |
| `WM.APP.0104` Typed row editing | selected row identity; proposed values | — | insert row; update row; delete selected rows | — | P1 [S380][S380] [S381][S381] |
| `WM.APP.0105` SQL and script execution | query result; query error | — | — | execute SQL; execute SQL file | P2 [S382][S382] [S383][S383] |
| `WM.APP.0106` Database roles, groups and object privileges | users; role/group membership; database/object grants | — | create/edit/delete user/group; set password; grant/revoke privileges | — | P1 [S384][S384] [S385][S385] [S386][S386] [S387][S387] [S388][S388] [S389][S389] |
| `WM.APP.0107` Host-based connection policy | ordered pg_hba entries; auth methods; network/database/user scope | — | add/edit/delete/reorder connection rule | — | P1 [S390][S390] [S391][S391] [S392][S392] [S393][S393] |
| `WM.APP.0108` Logical backup, restore and import | backup format; table scope; destination; schedule | — | set backup schedule | pg_dump; pg_restore; import CSV/SQL; download backup | P1 [S394][S394] [S395][S395] [S396][S396] [S397][S397] [S398][S398] |
| `WM.APP.0109` Config, lifecycle and config-only backup | pg_hba config files; manual config | daemon state | — | start; stop; restart/apply where configured; backup/restore pg_hba config | P1 [S399][S399] [S400][S400] [S401][S401] [S402][S402] [S366][S366] |

#### Procmail Mail Filter (`procmail`)

**Reference implementation:** Lossless recipe AST with typed conditions/actions and safe file-delivery targets; opaque unsupported recipes. [manifest][S027] [pinned official documentation][S403]

**Native proposal:** Delivery user or global mail authority.

**Privilege:** Bound include recursion and regex work; parse without executing recipe commands.

**Safety:** Configuration interpreter, not a long-running service version UI.

**Performance:** Pipe delivery and include paths are code-execution surfaces. Do not offer arbitrary command recipes through a general configure grant..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0110` Global recipes, ordering and matching conditions | recipe order; conditions; flags; delivery destinations | — | create/edit/delete recipe; reorder recipes | — | P2 [S404][S404] [S405][S405] [S406][S406] [S407][S407] |
| `WM.APP.0111` Recipe variables, include files and conditional blocks | variables; include/conditional structure | — | set variable; set include; set conditional block | — | P2 [S408][S408] [S409][S409] |
| `WM.APP.0112` Manual recipe source editing | raw recipe text | — | edit raw recipes | — | P2 [S410][S410] |

#### ProFTPD Server (`proftpd`)

**Reference implementation:** Lossless FTP config scopes, users/path grants and lifecycle identity; scoped validation action. [manifest][S028] [pinned official documentation][S411]

**Native proposal:** Config owner/root; delegated virtual-host/directory ACL only if path-safe.

**Privilege:** Parse changed includes; index virtual hosts/directories once; bounded FTP health probe.

**Safety:** get_proftpd_version and test_config; all-options claim depends on installed ProFTPD modules and versions.

**Performance:** FTP authentication may expose credentials. Typed anonymous roots and upload paths must not enable privileged writes or arbitrary daemon modules..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0113` FTP version, config scopes and service mode | version; module config; standalone/inetd mode; virtual servers | FTP running state | — | — | P0 [S412][S412] [S413][S413] |
| `WM.APP.0114` Virtual and anonymous FTP server definitions | virtual listener/name; anonymous root; server identity | — | create/edit/delete virtual server; configure anonymous FTP | — | P1 [S414][S414] [S415][S415] [S416][S416] |
| `WM.APP.0115` Directory and ftpaccess policy | directory scope; .ftpaccess; chroot/home restrictions | — | create/edit/delete directory scope; set .ftpaccess rules; set home confinement | — | P1 [S417][S417] [S418][S418] [S419][S419] |
| `WM.APP.0116` Login authorization and command limits | user/group login rules; IP access rules; FTP command limits | — | set allowed users/groups; set deny users; set command/IP limits | — | P1 [S420][S420] [S421][S421] [S422][S422] |
| `WM.APP.0117` Uploads, concurrency, messages and logging | transfer limits; concurrent login limits; messages; log paths | — | set upload policy; set concurrency limits; set message files; set logs | — | P1 [S423][S423] [S424][S424] [S425][S425] |
| `WM.APP.0118` Validation, apply and lifecycle | syntax test result | process status | — | test config; apply; start; stop | P0 [S413][S413] [S426][S426] [S427][S427] [S428][S428] |
| `WM.APP.0119` FTP configuration backup restore | config/include membership | — | — | backup config; restore config | P1 [S429][S429] |

#### QMail Mail Server (`qmailadmin`)

**Reference implementation:** qmail/control files, .qmail aliases, users/assign, queue files and qmail process controls. [manifest][S029]

**Native proposal:** Bounded Qmail config/queue metadata provider; typed aliases/routes with explicit regeneration and daemon apply.

**Privilege:** Qmail owner/root; message-content read permission separate.

**Safety:** Aliases can invoke programs. Queue deletion is irreversible; do not copy raw file-edit or pipe destinations into typed alias actions.

**Performance:** Page queue and aliases; no default body reads; incremental log relation.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0120` Qmail instance and control options | installed directories; local/recipient/bad-domain lists; control options | qmail process state | — | set domain/recipient/control options | P2 [S430][S430] [S431][S431] [S432][S432] [S433][S433] [S434][S434] |
| `WM.APP.0121` Aliases, virtual domains and delivery routes | aliases; virtual domains; SMTP routes; percent-hack rules | — | create/edit/delete alias; create/edit/delete virtual mapping; set routes; set percent-hack policy | — | P2 [S435][S435] [S436][S436] [S437][S437] [S438][S438] |
| `WM.APP.0122` Qmail user assignments | users/assign mappings | — | create/edit/delete assignment | — | P2 [S439][S439] [S440][S440] |
| `WM.APP.0123` Queue inspection and deletion | queue metadata; private message body/attachments | queue state | — | delete selected queue entry; delete selected queue batch | P2 [S441][S441] [S442][S442] [S443][S443] [S444][S444] [S445][S445] |
| `WM.APP.0124` Qmail lifecycle and configuration backup | backup control file membership | process state | — | start; stop; backup config; restore config and restart | P2 [S446][S446] [S447][S447] [S448][S448] |

#### Samba Windows File Sharing (`samba`)

**Reference implementation:** Lossless smb.conf shares AST; native service identity; versioned SMB/SAMR or Samba API adapter only after public stability review; typed share/users/actions. [manifest][S030] [pinned official documentation][S449]

**Native proposal:** Read config and permitted session metadata; Samba account admin, filesystem ACL and service authorities separate.

**Privilege:** Cache shares and groups; bound session/open-file pages; no recursive share traversal.

**Safety:** get_samba_version invokes configured Samba binaries; OS support list includes Linux, BSD, macOS and legacy Unix, not modern runtime proof.

**Performance:** Share paths, force-user and scripts can cross privilege boundaries. Never return password hashes; disconnect and password-sync need separate grants..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0125` Samba and winbind instance discovery | version; config; shares; daemon paths | smbd/nmbd/winbind state | — | — | P0 [S450][S450] [S451][S451] |
| `WM.APP.0126` File-share creation, copying and removal | share path/name; copied defaults | — | create/edit/delete share; copy share; set global share defaults | — | P1 [S452][S452] [S453][S453] [S454][S454] [S455][S455] |
| `WM.APP.0127` Share access, security and filesystem behavior | valid users/groups; read/write grants; create masks; case/name mapping | — | set share security; set file masks; set name/case rules; set share misc flags | — | P1 [S456][S456] [S457][S457] [S458][S458] [S459][S459] |
| `WM.APP.0128` Printer shares and print server integration | print shares; print command/backend options | — | create/edit print share; set print defaults/options | — | P1 [S460][S460] [S461][S461] [S462][S462] |
| `WM.APP.0129` Samba accounts, groups and Unix synchronization | Samba user/group metadata; sync settings | — | create/edit/delete/disable Samba user; set password; set group mapping; set Unix sync | — | P1 [S463][S463] [S464][S464] [S465][S465] [S466][S466] [S467][S467] |
| `WM.APP.0130` Network identity and authentication policy | workgroup; bind/network options; auth backend; password policy | — | set network/name/bind policy; set auth/password policy | — | P1 [S468][S468] [S469][S469] [S470][S470] [S471][S471] |
| `WM.APP.0131` Active sessions and disconnect controls | connected clients; open shares/files | session refresh | — | disconnect selected client; disconnect selected clients | P1 [S472][S472] [S473][S473] [S474][S474] |
| `WM.APP.0132` Winbind configuration and service control | winbind settings; service state | — | set winbind config | start/stop/restart winbind | P1 [S475][S475] [S476][S476] [S477][S477] [S478][S478] |
| `WM.APP.0133` Samba daemon and config backup restore | configuration backup membership | server state | — | start; stop; restart; backup config; restore config | P1 [S479][S479] [S480][S480] [S481][S481] [S482][S482] |

#### Squid Report Generator (`sarg`)

**Reference implementation:** sarg.conf, Squid log inputs, generated HTML report directories; sarg -v and scheduled report generation. [manifest][S031]

**Native proposal:** Bounded proxy-log aggregate collector; explicit report artifact job and schedule; no HTML frontend import.

**Privilege:** Read approved proxy logs; output directory owner and job authority.

**Safety:** Reports expose browsing histories and user identities. External reports are untrusted content, not data to render in privileged UI.

**Performance:** Incremental aggregation with time/byte caps; stream reports; avoid repeated full-log analytics.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0134` SARG version, log inputs and report privacy | version; input log configuration; report options; style | — | set input/report/style options | — | P2 [S483][S483] [S484][S484] [S485][S485] [S486][S486] |
| `WM.APP.0135` SARG explicit report generation and output | existing reports; run output | — | — | generate report; view report artifact | P2 [S487][S487] [S488][S488] |
| `WM.APP.0136` Scheduled SARG reports | schedule definition | — | create/edit/disable schedule | — | P2 [S489][S489] |

#### Sendmail Mail Server (`sendmail`)

**Reference implementation:** Lossless supported Sendmail map/config models; typed map rebuild and queue actions; fixed M4 validation job only for trusted config. [manifest][S032] [pinned official documentation][S490]

**Native proposal:** Mail owner/root; message-content read and queue mutation authority separate.

**Privilege:** Page maps/queue; do not rebuild all maps for observation; rotate-aware log reads.

**Safety:** get_sendmail_version and configured map compiler paths; legacy OS defaults are reference claims only.

**Performance:** M4/config can execute code; alias pipe/file delivery is dangerous. Expose typed destinations, not arbitrary compiler text..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0137` Sendmail instance, domains and listener options | version; local domains; masquerading; ports; options | sendmail state | — | set local domains; set masquerading; set listener/daemon options | P1 [S491][S491] [S492][S492] [S493][S493] [S494][S494] [S495][S495] |
| `WM.APP.0138` Aliases and delivery destinations | alias metadata; target type | — | create/edit/delete alias; set forward/autoreply/filter configuration | — | P1 [S496][S496] [S497][S497] [S498][S498] [S499][S499] |
| `WM.APP.0139` Relay policy and access maps | relay hosts; access rules; trusted users | — | set relay rules; set access rules; set trusted users | — | P1 [S500][S500] [S501][S501] [S502][S502] |
| `WM.APP.0140` Virtual, generic and domain routing maps | virtual address; generic address; domain/mailertable records | — | create/edit/delete address mapping; set mailer/domain route | — | P1 [S503][S503] [S504][S504] [S505][S505] [S506][S506] |
| `WM.APP.0141` M4 feature and configuration compilation | enabled M4 features; .mc/.cf source | — | set approved feature options | build sendmail configuration | P2 [S507][S507] [S508][S508] [S509][S509] |
| `WM.APP.0142` Mail queue, private messages and delivery controls | queue age/reasons; selected body/attachments | queue status | — | flush queue; delete selected/all queue messages; move selected message | P1 [S510][S510] [S511][S511] [S512][S512] [S513][S513] [S514][S514] [S515][S515] |
| `WM.APP.0143` Daemon lifecycle and configuration restore | config and referenced map backup scope | daemon state | — | start; stop; backup config; restore config and restart | P1 [S516][S516] [S517][S517] [S518][S518] |

#### SpamAssassin Mail Filter (`spam`)

**Reference implementation:** Typed spam rule preference and metadata provider; explicit integration/apply; sanitized threshold and allow/block rules. [manifest][S033] [pinned official documentation][S519]

**Native proposal:** User prefs owner versus global mail/service rights; DB/LDAP grants separately.

**Privilege:** Cache selected rules; bound address lists and DB pages; never test on private mail without grant.

**Safety:** get_spamassassin_version invokes -V; optional DBI, Net::LDAP, Amavis and auto-whitelist support are conditional.

**Performance:** User preferences, SQL/LDAP secrets and whitelist senders are private. Command/plugin rule execution is not safe free-form configuration..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0144` SpamAssassin version and integration discovery | version; global/user prefs; DB/LDAP backend; Amavis/Procmail integration state | — | — | — | P1 [S520][S520] [S521][S521] |
| `WM.APP.0145` Spam preferences and content handling | allow/block lists; scores; headers; report text; user policy | — | set allow/block lists; set rule scores; set header/report policy; set user privileges | — | P1 [S522][S522] [S523][S523] [S524][S524] [S525][S525] [S526][S526] [S527][S527] |
| `WM.APP.0146` SQL/LDAP preference backend and auto-whitelist records | backend metadata; permitted auto-whitelist records | — | set backend credential refs | delete selected auto-whitelist entries; clear auto-whitelist | P1 [S528][S528] [S529][S529] [S530][S530] [S531][S531] |
| `WM.APP.0147` Delivery integration and daemon apply | configured Procmail/Amavis policy | — | set Procmail integration; set Amavis integration | setup spam filtering; apply/restart spamd where configured | P1 [S532][S532] [S533][S533] [S534][S534] [S535][S535] |

#### SQLite Database Browser (`sqlite`)

**Reference implementation:** DBI and DBD::SQLite library; file ACL and Unix user switch; SQLite authorizer, limits and PRAGMA controls. [manifest][S008]

**Native proposal:** Native SQLite API or audited Go binding with read-only opens, nofollow isolation, authorizer, limits, progress handler/interrupt and typed row/schema operations.

**Privilege:** Explicit database path root and file owner; SQL-write independent from row editing; non-root identity preferred.

**Safety:** Source already denies ATTACH/DETACH, load_extension/readfile/writefile and temp directory PRAGMA escape. Preserve protections; bounded results alone do not bound query CPU.

**Performance:** Keyset row pages; result row/byte/value limits; lock timeout and CPU deadline; do not copy live DB files without backup API.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0148` SQLite file identity, versions and allowed-path access | selected file metadata; SQLite version; DBD::SQLite version; recent permitted paths | — | — | — | P0 [S536][S536] [S537][S537] [S538][S538] |
| `WM.APP.0149` SQLite tables, views, columns and indexes | schema objects; column metadata; index metadata | — | — | — | P1 [S539][S539] [S540][S540] [S538][S538] |
| `WM.APP.0150` SQLite row browsing and stable identities | paged row values; rowid/primary-key identity | — | — | — | P1 [S540][S540] [S538][S538] |
| `WM.APP.0151` SQLite typed row mutations | selected row and proposed values | — | insert row; update row; delete selected rows | — | P1 [S541][S541] [S542][S542] |
| `WM.APP.0152` SQLite schema mutations and file creation | proposed schema | — | create database file; create table; rename table; add/rename/drop column; drop table | — | P1 [S537][S537] [S543][S543] [S544][S544] [S545][S545] [S546][S546] [S547][S547] |
| `WM.APP.0153` SQLite single-statement SQL sandbox | bounded result columns/rows; truncation reason | — | — | execute single SQL statement | P2 [S548][S548] [S538][S538] |

#### Squid Proxy Server (`squid`)

**Reference implementation:** Lossless Squid AST; typed ordered ACL/access graph; bounded configured cache-manager reads; native service control. [manifest][S034] [pinned official documentation][S549]

**Native proposal:** Read config/approved logs; Squid owner/root and separate purge/cache-write authority.

**Privilege:** Index ordered ACL references; bound cachemgr requests and log windows; no per-request process spawning.

**Safety:** Source detects configured Squid version and adapts directives; optional external helpers/report tools are not core functionality.

**Performance:** Proxy rules can expose internal services. External helpers and auth programs are executable configuration; cache purge can disrupt clients..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0154` Squid version, include graph and status | version; configuration; cache directories | daemon state | — | — | P0 [S550][S550] [S551][S551] |
| `WM.APP.0155` Proxy listeners, peers and forwarding | HTTP/ICP ports; peer cache hosts; forwarding choices | — | set listener ports; set peer hosts; set forwarding policy | — | P1 [S552][S552] [S553][S553] [S554][S554] |
| `WM.APP.0156` Ordered ACLs and request/reply access rules | ACL definitions; HTTP/ICP/reply rule order | — | create/edit/delete ACL; create/edit/delete/reorder access rule | — | P1 [S555][S555] [S556][S556] [S557][S557] [S558][S558] [S559][S559] |
| `WM.APP.0157` Proxy authentication and local users | auth helper metadata; password-file user metadata | — | set auth method; set helper configuration; create/edit/delete user | — | P1 [S560][S560] [S561][S561] |
| `WM.APP.0158` Memory, disk cache and refresh policy | memory/disk limits; refresh patterns; cache/no-cache rules | — | set cache/memory limits; set refresh rules; set cache allow/deny policy | — | P1 [S562][S562] [S563][S563] [S564][S564] [S565][S565] [S566][S566] |
| `WM.APP.0159` Delay pools and bandwidth policy | delay pools; access assignments | — | create/edit/delete/reorder pool; set pool bandwidth/access | — | P1 [S567][S567] [S568][S568] [S569][S569] |
| `WM.APP.0160` Log, headers, external programs and administration | log paths; header access; admin options; helper paths | — | set logs; set header rules; set admin options; set approved helper refs | — | P1 [S570][S570] [S571][S571] [S572][S572] [S573][S573] |
| `WM.APP.0161` Cache manager, purge and cache initialization | configured cache-manager statistics | — | — | query cache manager; purge selected URL; initialize/clear cache; fix cache directory ownership | P2 [S574][S574] [S575][S575] [S576][S576] [S577][S577] [S578][S578] |
| `WM.APP.0162` Squid lifecycle and config backup restore | configuration backup scope | process state | — | start; stop; restart/apply; backup config; restore config | P1 [S579][S579] [S580][S580] [S581][S581] [S582][S582] |

#### SSH Server (`sshd`)

**Reference implementation:** Lossless SSH config and public-key metadata; native service/socket identity; fixed sshd -t/-T validation action; staged lockout-safe reload. [manifest][S035] [pinned official documentation][S583]

**Native proposal:** Read public config/keys only; user key ownership; privileged daemon config/service rights separate.

**Privilege:** Cache include/Match graph; never read private-key bodies; bound audit/log pages.

**Safety:** Webmin distinguishes OpenSSH, commercial SSH and Sun SSH. Current upstream OpenSSH documents -t/-T and -V, but availability must be gated locally.

**Performance:** Keep current connection and emergency access. Match semantics and socket activation matter; stop/reload can remove sole management path..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0163` SSH implementation, config and socket activation | OpenSSH/commercial/Sun variant; version; daemon/client config; socket-unit relation | SSH service state | — | — | P0 [S584][S584] [S585][S585] |
| `WM.APP.0164` Server authentication, authorization and crypto policy | auth methods; root/user/group policy; key algorithms; forwarding options | — | set login/auth/access policy; set allowed algorithms; set forwarding policy | — | P1 [S586][S586] [S587][S587] [S588][S588] |
| `WM.APP.0165` SSH listeners and host-client configuration | listen addresses/ports; per-host SSH client options | — | set listeners; create/edit/delete Host entry | — | P1 [S589][S589] [S590][S590] [S591][S591] |
| `WM.APP.0166` Per-user SSH key setup and synchronization | public keys; key metadata; sync policy | — | set authorized public keys; set user key setup/sync rules | — | P1 [S592][S592] [S593][S593] |
| `WM.APP.0167` SSH validation and lockout-safe lifecycle | proposed config diff; validation/effective config result | daemon/socket-unit state | — | start; stop; reload/restart socket/service | P0 [S594][S594] [S595][S595] [S596][S596] [S585][S585] |
| `WM.APP.0168` SSH configuration backup restore | server/client config; referenced key-file membership | — | — | backup config; restore config; reload restored configuration | P1 [S597][S597] |

#### Webalizer Logfile Analysis (`webalizer`)

**Reference implementation:** Bounded access-log aggregate collector; explicit report artifact job and schedule. [manifest][S036] [pinned official documentation][S598]

**Native proposal:** Approved log read; report directory owner and scheduler authority.

**Privilege:** Incremental time-window aggregates; cache reports; cap output and retained runs.

**Safety:** UI requires Webalizer 2.0+ and detects version via -V; cron dependency.

**Performance:** Access logs and reports contain personal data; no remote report publication by default..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0169` Webalizer version, log sources and report settings | version; per-log/global settings; report paths | — | add/edit/delete log source; set per-log/global report options | — | P2 [S599][S599] [S600][S600] [S601][S601] |
| `WM.APP.0170` Explicit report generation and artifact access | generated reports; generation output | — | — | generate selected reports; view report | P2 [S602][S602] [S603][S603] [S604][S604] |
| `WM.APP.0171` Scheduled logfile analysis | per-log schedule | — | set/disable report schedule | — | P2 [S605][S605] [S600][S600] |

### Tools: file workflows, runtimes, monitoring, transfers, and execution boundaries

#### Perl Modules (`cpan`)

**Reference implementation:** Package-ecosystem module inventory proposal; typed source/artifact install plan only through separate package capability. [manifest][S037] [pinned official documentation][S606]

**Native proposal:** Perl library read; write/build authority separate and potentially root.

**Privilege:** Read packlist/module metadata only; no CPAN network request or module import on discovery.

**Safety:** Perl/module versions and Perl library paths are reported; Windows excluded by manifest.

**Performance:** Perl installers and build hooks execute code. Never install missing dependencies automatically during read-only collection..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0172` Installed Perl module names, versions and provenance | module names; versions; library paths; packlist entries | — | — | — | P2 [S607][S607] [S608][S608] |
| `WM.APP.0173` Perl module source download and installation | download/install result | — | — | download source; build/install CPAN/local module | P2 [S609][S609] [S610][S610] [S611][S611] |
| `WM.APP.0174` Perl module removal | installed file membership | — | — | uninstall selected module; delete installed module files | P2 [S612][S612] [S613][S613] [S614][S614] |

#### Custom Commands (`custom`)

**Reference implementation:** Named typed action registry with structured argument schemas and resource scopes; no general command/file/SQL endpoint. [manifest][S038] [pinned official documentation][S615]

**Native proposal:** Definition authority is code-execution authority; run grants restricted per named action.

**Privilege:** Bound queues/output/time; reuse native collectors instead of shelling out for telemetry.

**Safety:** Depends on proc; timeout and execution user configurable.

**Performance:** Do not inherit parameter-to-shell substitution or arbitrary file editors. Each retained action needs independent threat model and audit..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0175` Named command presets and typed parameters | preset definitions; allowed execution users; parameter schema | — | create/edit/delete command definition | run selected preset locally/remotely | P2 [S616][S616] [S617][S617] [S618][S618] |
| `WM.APP.0176` Preset file editors | declared editor paths; current file content | — | create/edit file-editor preset; edit file via preset | — | P2 [S619][S619] [S620][S620] |
| `WM.APP.0177` Preset database queries | stored database query definitions; query results | — | create/edit SQL preset | run SQL preset | P2 [S621][S621] [S622][S622] [S623][S623] |

#### File Manager (`filemin`)

**Reference implementation:** Reuse Broker read-only filesystem; propose descriptor-relative typed mutation intents with expected identity/digest and allowed roots. [manifest][S039] [pinned official documentation][S624]

**Native proposal:** Filesystem ownership and scoped mutation grants; ACL/chown/security-label writes may need elevation.

**Privilege:** Paged listings; streaming copy; bounded search/archive entries/expansion; cancellation with partial-state receipts.

**Safety:** HTML File Manager is core since 1.762; per-operation OS/helper availability varies.

**Performance:** No broad editor or recursive root operation. Defend symlinks, traversal, hardlinks, archive bombs and cross-filesystem moves..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0178` Scoped directory listings, metadata, preview and downloads | directory entries; stat metadata; bounded file preview; selected file bytes | — | — | — | P0 [S625][S625] [S626][S626] [S627][S627] |
| `WM.APP.0179` Scoped filename and content search | matching paths; search metadata | — | — | run bounded file search | P1 [S628][S628] |
| `WM.APP.0180` File and directory creation and content replacement | target metadata; content diff | — | create file; create directory; replace file content | — | P1 [S629][S629] [S630][S630] [S631][S631] |
| `WM.APP.0181` Copy, move, rename and deletion | source/destination identity; conflict preview | — | — | copy selected; move selected; rename selected; delete selected | P1 [S632][S632] [S633][S633] [S634][S634] [S635][S635] [S636][S636] |
| `WM.APP.0182` Ownership, mode and extended ACL changes | UID/GID/mode; ACL entries | — | set owner/group; set mode; set POSIX ACL | — | P1 [S637][S637] [S638][S638] [S639][S639] |
| `WM.APP.0183` Linux attributes and SELinux labels | file attributes; security context | — | set file attributes; set SELinux context | — | P1 [S640][S640] [S641][S641] |
| `WM.APP.0184` Archive creation and extraction | archive metadata; entry preview | — | — | compress selected files; extract approved archive | P1 [S642][S642] [S643][S643] |
| `WM.APP.0185` Upload and remote fetch into scoped root | transfer job state | — | — | upload files; fetch explicit URL to file | P1 [S644][S644] [S645][S645] |
| `WM.APP.0186` Per-user bookmarks and file operation preferences | bookmark roots; presentation preferences | — | add/remove bookmark; set operation preferences | — | P2 [S646][S646] [S647][S647] |

#### Protected Web Directories (`htaccess-htpasswd`)

**Reference implementation:** Typed directory-auth scope with allowed roots, opaque hashes and write-only password actions. [manifest][S040] [pinned official documentation][S648]

**Native proposal:** Directory/file owner; Apache override permission; explicit auth admin grant.

**Privilege:** Index only declared web roots; preserve unrelated directives.

**Safety:** Depends on useradmin and apache; HTTP auth support varies by Apache module.

**Performance:** Require AllowOverride AuthConfig or equivalent effective policy. Never expose hash contents or expand into arbitrary .htaccess code editing..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0187` Protected-directory scopes and realms | protected roots; AuthType/realm; password/group file refs | — | create/edit/delete directory protection | — | P1 [S649][S649] [S650][S650] |
| `WM.APP.0188` HTTP password-file users | user metadata | — | create/edit/delete user; set password | — | P1 [S651][S651] |
| `WM.APP.0189` HTTP auth group membership | group names/members | — | create/edit/delete group; set members | — | P1 [S652][S652] |

#### PHP Configuration (`phpini`)

**Reference implementation:** Lossless INI/FPM scope model; typed safe settings and extension metadata; explicit version-scoped validation/apply. [manifest][S041] [pinned official documentation][S653]

**Native proposal:** Config owner; global extension/package authority separate from per-pool edits.

**Privilege:** No phpinfo or application execution during observation; parse bounded files and package metadata.

**Safety:** PHP binary/version shown per config; optional module installation depends on software integration.

**Performance:** Extensions and auto_prepend/auto_append functions are code-execution surfaces. Separate pool credentials and package mutations..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0190` PHP versions, INI and FPM pool configuration discovery | PHP binary/version; ini paths; FPM pool files; extension configs | — | — | — | P0 [S654][S654] [S655][S655] [S656][S656] |
| `WM.APP.0191` PHP variables, paths and database settings | variable settings; include paths; database defaults | — | set approved variable/dir/database options | — | P1 [S657][S657] [S658][S658] [S659][S659] |
| `WM.APP.0192` PHP resource, error and session policy | execution/memory limits; error display/logging; session configuration | — | set limits; set error/log policy; set session policy | — | P1 [S660][S660] [S661][S661] [S662][S662] |
| `WM.APP.0193` PHP dangerous-function and miscellaneous policy | disabled functions; misc directives | — | set disabled-function policy; set approved miscellaneous directives | — | P1 [S663][S663] [S664][S664] |
| `WM.APP.0194` PHP extensions and version package operations | installed/available PHP package metadata; extension settings | — | enable/disable extension | install PHP version/extension; remove PHP package | P2 [S665][S665] [S666][S666] [S667][S667] [S668][S668] |
| `WM.APP.0195` Raw PHP configuration editing | raw INI/FPM text | — | edit raw selected file | — | P2 [S669][S669] |

#### Command Shell (`shell`)

**Reference implementation:** Do not add Broker shell API; map approved operator needs to named typed actions. [manifest][S042] [pinned official documentation][S670]

**Native proposal:** Shell access is arbitrary code execution, not an observe grant.

**Privilege:** No shell-based telemetry; bounded output/jobs only if separate terminal product exists.

**Safety:** Non-interactive only; proc/OS shell semantics vary.

**Performance:** Reference capability catalogued, not approved for Broker transport..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0196` Non-interactive arbitrary shell and history | command output; history | — | — | execute command; repeat command; clear history | P2 [S671][S671] |

#### System and Server Status (`status`)

**Reference implementation:** Broker bounded typed health observations; SDK continuity; orchestrator schedules, failure policies and named remediation; Console/IDE state views. [manifest][S043] [pinned official documentation][S672]

**Native proposal:** Observe permission per service/network target; SQL and remote credentials explicit; remediation has separate action grant.

**Privilege:** Shared subscriptions, jittered bounded concurrency, per-target deadlines, bounded history and backpressure.

**Safety:** 55 handler files at pinned revision; dependencies differ by monitor type.

**Performance:** Unknown, missing, timeout, collector error and target-down are distinct. Never run arbitrary remediation shell or user SQL as monitoring..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0197` Monitor definitions, templates and permissions | monitor types; definitions; templates; allowed hosts | — | create/edit/delete monitor; create/edit/delete template | — | P1 [S673][S673] [S674][S674] [S675][S675] [S676][S676] [S677][S677] |
| `WM.APP.0198` Health state and last-known result semantics | up/down/missing/timeout/remote-error states; last scheduled status | manual or scheduled status refresh | — | — | P0 [S678][S678] [S679][S679] [S680][S680] |
| `WM.APP.0199` Health schedules, repeated-failure counters and history | schedule; failure counters; last notification; history | — | set schedule; set failure threshold; set notification/repeat policy | — | P0 [S681][S681] [S680][S680] |
| `WM.APP.0200` Failure and recovery notifications | notification recipients; last sent status | — | set email/pager/SNMP notification policy | send configured notification | P1 [S682][S682] [S681][S681] [S680][S680] |
| `WM.APP.0201` Local versus remote check execution placement | observer host; target host; Webmin group; per-host status | — | set check hosts/groups; set command execution location | — | P0 [S674][S674] [S680][S680] |
| `WM.APP.0202` Failure, recovery and timeout remediation | configured command definitions | — | set up/down/timeout command policy | run configured command on local or observing remote host | P2 [S674][S674] [S683][S683] |
| `WM.APP.0203` Query and command monitor trust boundary | SQL driver/configuration; command definition; test result | — | — | execute arbitrary SQL/command probe | P2 [S684][S684] [S685][S685] |
| `WM.APP.0204` Remote Webmin liveness and uptime | monitor configuration and last result | scheduled/manual remote webmin liveness and uptime | set threshold and permitted parameters | — | P1 [S686][S686] |
| `WM.APP.0205` Apache PID/service availability | monitor configuration and last result | scheduled/manual apache pid/service availability | set threshold and permitted parameters | — | P1 [S687][S687] |
| `WM.APP.0206` BIND PID/service availability | monitor configuration and last result | scheduled/manual bind pid/service availability | set threshold and permitted parameters | — | P1 [S688][S688] |
| `WM.APP.0207` File or directory change detection | monitor configuration and last result | scheduled/manual file or directory change detection | set threshold and permitted parameters | — | P1 [S689][S689] |
| `WM.APP.0208` Filesystem space consumption rate | monitor configuration and last result | scheduled/manual filesystem space consumption rate | set threshold and permitted parameters | — | P1 [S690][S690] |
| `WM.APP.0209` ISC DHCP PID/service availability | monitor configuration and last result | scheduled/manual isc dhcp pid/service availability | set threshold and permitted parameters | — | P1 [S691][S691] |
| `WM.APP.0210` DNS answer/address expectation | monitor configuration and last result | scheduled/manual dns answer/address expectation | set threshold and permitted parameters | — | P1 [S692][S692] |
| `WM.APP.0211` Dovecot service availability | monitor configuration and last result | scheduled/manual dovecot service availability | set threshold and permitted parameters | — | P1 [S693][S693] |
| `WM.APP.0212` Directory disk-usage threshold | monitor configuration and last result | scheduled/manual directory disk-usage threshold | set threshold and permitted parameters | — | P1 [S694][S694] |
| `WM.APP.0213` Command exit/output expectation | monitor configuration and last result | scheduled/manual command exit/output expectation | set threshold and permitted parameters | — | P2 [S685][S685] |
| `WM.APP.0214` Fail2Ban service availability | monitor configuration and last result | scheduled/manual fail2ban service availability | set threshold and permitted parameters | — | P1 [S695][S695] |
| `WM.APP.0215` File existence and metadata predicates | monitor configuration and last result | scheduled/manual file existence and metadata predicates | set threshold and permitted parameters | — | P1 [S696][S696] |
| `WM.APP.0216` FirewallD service availability | monitor configuration and last result | scheduled/manual firewalld service availability | set threshold and permitted parameters | — | P1 [S697][S697] |
| `WM.APP.0217` FTP test-download health | monitor configuration and last result | scheduled/manual ftp test-download health | set threshold and permitted parameters | — | P1 [S698][S698] |
| `WM.APP.0218` HostSentry process availability | monitor configuration and last result | scheduled/manual hostsentry process availability | set threshold and permitted parameters | — | P2 [S699][S699] |
| `WM.APP.0219` HTTP response expectation | monitor configuration and last result | scheduled/manual http response expectation | set threshold and permitted parameters | — | P1 [S700][S700] |
| `WM.APP.0220` Interface up/down state | monitor configuration and last result | scheduled/manual interface up/down state | set threshold and permitted parameters | — | P1 [S701][S701] |
| `WM.APP.0221` IMAP login and folder access | monitor configuration and last result | scheduled/manual imap login and folder access | set threshold and permitted parameters | — | P1 [S702][S702] |
| `WM.APP.0222` inetd process availability | monitor configuration and last result | scheduled/manual inetd process availability | set threshold and permitted parameters | — | P1 [S703][S703] |
| `WM.APP.0223` Boot-service native status | monitor configuration and last result | scheduled/manual boot-service native status | set threshold and permitted parameters | — | P1 [S704][S704] |
| `WM.APP.0224` LDAP bind/search health | monitor configuration and last result | scheduled/manual ldap bind/search health | set threshold and permitted parameters | — | P1 [S705][S705] |
| `WM.APP.0225` Host load threshold | monitor configuration and last result | scheduled/manual host load threshold | set threshold and permitted parameters | — | P1 [S706][S706] |
| `WM.APP.0226` Mail queue length threshold | monitor configuration and last result | scheduled/manual mail queue length threshold | set threshold and permitted parameters | — | P1 [S707][S707] |
| `WM.APP.0227` Email round-trip autoresponder health | monitor configuration and last result | scheduled/manual email round-trip autoresponder health | set threshold and permitted parameters | — | P2 [S708][S708] |
| `WM.APP.0228` Free memory threshold | monitor configuration and last result | scheduled/manual free memory threshold | set threshold and permitted parameters | — | P1 [S709][S709] |
| `WM.APP.0229` mon daemon availability | monitor configuration and last result | scheduled/manual mon daemon availability | set threshold and permitted parameters | — | P2 [S710][S710] |
| `WM.APP.0230` MySQL/MariaDB connection health | monitor configuration and last result | scheduled/manual mysql/mariadb connection health | set threshold and permitted parameters | — | P1 [S711][S711] |
| `WM.APP.0231` NFS server process availability | monitor configuration and last result | scheduled/manual nfs server process availability | set threshold and permitted parameters | — | P1 [S712][S712] |
| `WM.APP.0232` File freshness threshold | monitor configuration and last result | scheduled/manual file freshness threshold | set threshold and permitted parameters | — | P1 [S713][S713] |
| `WM.APP.0233` PHP-FPM service health | monitor configuration and last result | scheduled/manual php-fpm service health | set threshold and permitted parameters | — | P1 [S714][S714] |
| `WM.APP.0234` ICMP reachability | monitor configuration and last result | scheduled/manual icmp reachability | set threshold and permitted parameters | — | P1 [S715][S715] |
| `WM.APP.0235` PortSentry process availability | monitor configuration and last result | scheduled/manual portsentry process availability | set threshold and permitted parameters | — | P2 [S716][S716] |
| `WM.APP.0236` Postfix service availability | monitor configuration and last result | scheduled/manual postfix service availability | set threshold and permitted parameters | — | P1 [S717][S717] |
| `WM.APP.0237` PostgreSQL connection health | monitor configuration and last result | scheduled/manual postgresql connection health | set threshold and permitted parameters | — | P1 [S718][S718] |
| `WM.APP.0238` Process count/presence threshold | monitor configuration and last result | scheduled/manual process count/presence threshold | set threshold and permitted parameters | — | P1 [S719][S719] |
| `WM.APP.0239` ProFTPD service availability | monitor configuration and last result | scheduled/manual proftpd service availability | set threshold and permitted parameters | — | P1 [S720][S720] |
| `WM.APP.0240` Qmail process availability | monitor configuration and last result | scheduled/manual qmail process availability | set threshold and permitted parameters | — | P1 [S721][S721] |
| `WM.APP.0241` Database query expected-result health | monitor configuration and last result | scheduled/manual database query expected-result health | set threshold and permitted parameters | — | P2 [S684][S684] |
| `WM.APP.0242` RAID error/degraded state | monitor configuration and last result | scheduled/manual raid error/degraded state | set threshold and permitted parameters | — | P1 [S722][S722] |
| `WM.APP.0243` Package-update reboot requirement | monitor configuration and last result | scheduled/manual package-update reboot requirement | set threshold and permitted parameters | — | P1 [S723][S723] |
| `WM.APP.0244` Remote SSH login/command health | monitor configuration and last result | scheduled/manual remote ssh login/command health | set threshold and permitted parameters | — | P2 [S724][S724] |
| `WM.APP.0245` Samba daemon availability | monitor configuration and last result | scheduled/manual samba daemon availability | set threshold and permitted parameters | — | P1 [S725][S725] |
| `WM.APP.0246` Sendmail daemon availability | monitor configuration and last result | scheduled/manual sendmail daemon availability | set threshold and permitted parameters | — | P1 [S726][S726] |
| `WM.APP.0247` Hardware sensor threshold | monitor configuration and last result | scheduled/manual hardware sensor threshold | set threshold and permitted parameters | — | P1 [S727][S727] |
| `WM.APP.0248` OpenLDAP daemon availability | monitor configuration and last result | scheduled/manual openldap daemon availability | set threshold and permitted parameters | — | P1 [S728][S728] |
| `WM.APP.0249` SMTP greeting/TLS/auth health | monitor configuration and last result | scheduled/manual smtp greeting/tls/auth health | set threshold and permitted parameters | — | P1 [S729][S729] |
| `WM.APP.0250` Filesystem free bytes/inodes | monitor configuration and last result | scheduled/manual filesystem free bytes/inodes | set threshold and permitted parameters | — | P1 [S730][S730] |
| `WM.APP.0251` Squid daemon availability | monitor configuration and last result | scheduled/manual squid daemon availability | set threshold and permitted parameters | — | P1 [S731][S731] |
| `WM.APP.0252` SSH daemon availability | monitor configuration and last result | scheduled/manual ssh daemon availability | set threshold and permitted parameters | — | P1 [S732][S732] |
| `WM.APP.0253` TLS certificate date and optional hostname checks | monitor configuration and last result | scheduled/manual remote tls certificate validity | set threshold and permitted parameters | — | P1 [S733][S733] |
| `WM.APP.0254` TCP connection/banner expectation | monitor configuration and last result | scheduled/manual tcp connection/banner expectation | set threshold and permitted parameters | — | P1 [S734][S734] |
| `WM.APP.0255` Interface traffic rate threshold | monitor configuration and last result | scheduled/manual interface traffic rate threshold | set threshold and permitted parameters | — | P1 [S735][S735] |
| `WM.APP.0256` Usermin daemon availability | monitor configuration and last result | scheduled/manual usermin daemon availability | set threshold and permitted parameters | — | P1 [S736][S736] |
| `WM.APP.0257` Webmin daemon availability | monitor configuration and last result | scheduled/manual webmin daemon availability | set threshold and permitted parameters | — | P1 [S737][S737] |
| `WM.APP.0258` xinetd daemon availability | monitor configuration and last result | scheduled/manual xinetd daemon availability | set threshold and permitted parameters | — | P1 [S738][S738] |

#### HTTP Tunnel (`tunnel`)

**Reference implementation:** External application link descriptors; any separate brokered proxy must be explicit target-scoped capability, not generic relay. [manifest][S044] [pinned official documentation][S739]

**Native proposal:** Explicit destination and credential delegation.

**Privilege:** Bound redirects, response bytes and connection lifetime; never proxy by default.

**Safety:** HTTP application surface, not native daemon telemetry.

**Performance:** Generic HTTP tunneling risks SSRF and credential laundering. Do not inherit arbitrary destinations or remote admin cookies..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0259` HTTP application relay and credentials | declared remote link; relay output | — | set remote URL/credential config | proxy HTTP request through Webmin | P2 [S740][S740] [S741][S741] [S742][S742] [S743][S743] |

#### Upload and Download (`updown`)

**Reference implementation:** Typed bounded artifact transfers with digest, target root, quotas and job identity; explicit outbound URL authority. [manifest][S045] [pinned official documentation][S744]

**Native proposal:** File-read/write and network egress grants independent.

**Privilege:** Stream with byte caps and resumable explicit cursors; bound archive extraction.

**Safety:** Background/scheduled transfer uses underlying Webmin job/scheduler facilities.

**Performance:** No local inventory upload or remote fetch during research/observation. Prevent SSRF, traversal, implicit credential forwarding and overwrites..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0260` File upload and optional archive extraction | transfer result; target metadata | — | — | upload files; set owner/group; extract upload | P2 [S745][S745] |
| `WM.APP.0261` Scheduled remote fetch and cancellation | download job; destination; status | — | set download schedule | fetch explicit HTTP/FTP URL; cancel fetch | P2 [S746][S746] [S747][S747] |
| `WM.APP.0262` Server file download and preview | selected server file bytes | — | — | — | P2 [S748][S748] |

#### Terminal (`xterm`)

**Reference implementation:** Separate optional terminal product, not Broker arbitrary remote command; named typed actions cover admin workflows. [manifest][S046] [pinned official documentation][S749]

**Native proposal:** PTY/shell authority requires explicit session and user identity.

**Privilege:** Bound PTY buffers; close semantics must not silently kill detached jobs.

**Safety:** Docs identify sudo-only behavior since Webmin 2.200; WebSocket dependency.

**Performance:** Core Terminal can become root with ACL changes. Do not turn read-only service access into terminal access..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0263` Interactive WebSocket PTY session | terminal output; session identity | — | — | open shell; send input; resize PTY; close session | P2 [S750][S750] |

### Webmin administration: identity, delegation, jobs, certificates, audit, and recovery

#### Webmin Users (`acl`)

**Reference implementation:** Broker principal/capability/delegation model; OS identity binding; SDK scoped sessions; no Webmin userdb compatibility layer. [manifest][S047] [pinned official documentation][S751]

**Native proposal:** Separate auth admin, policy author, issuer and audit-reader roles; deny escalation beyond grantor scope.

**Privilege:** Cache policy with versioned revocation; bound group evaluation and session listing.

**Safety:** No per-module daemon version; depends on installed PAM/SSLeay/DBI/LDAP/OTP facilities.

**Performance:** Module visibility is not enough. Enforce action plus object/path/target scope server-side; never proxy shared root credentials..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0264` Webmin principal and group discovery | users; groups; memberships; module grants | — | — | — | P0 [S752][S752] [S753][S753] |
| `WM.APP.0265` Webmin user and group lifecycle | account metadata; group inheritance | — | create/edit/delete/rename user; create/edit/delete group; assign group | — | P1 [S754][S754] [S755][S755] [S756][S756] [S757][S757] |
| `WM.APP.0266` Per-module and object-level delegation | module ACL; effective per-resource restrictions | — | set module grants; set module-specific ACL; restrict managed users/groups | — | P0 [S758][S758] [S759][S759] |
| `WM.APP.0267` Unix password authentication and account synchronization | Unix-auth binding; sync settings | — | select Unix authentication; set Unix user conversion/sync policy | — | P1 [S760][S760] [S761][S761] [S762][S762] [S763][S763] |
| `WM.APP.0268` Password reset, expiry and self-service recovery | account credential policy | — | set password; set temporary password; disable password login | reset/forgotten-password workflow | P1 [S764][S764] [S754][S754] [S765][S765] |
| `WM.APP.0269` Login IP restrictions, permitted times and administrator scope | allow/deny ranges; permitted days/hours; ACL-admin restrictions | — | set per-user network/time policy; restrict users/modules administered | — | P0 [S754][S754] [S759][S759] |
| `WM.APP.0270` External SQL or LDAP identity storage | backend kind; endpoint; schema/class names; cache policy | — | configure MySQL/PostgreSQL/LDAP userdb; set TLS and credential refs; set cache timeout | — | P1 [S766][S766] [S767][S767] [S768][S768] |
| `WM.APP.0271` MFA enrollment, test and removal | provider metadata; enrollment state | — | enroll TOTP/Authy; remove MFA | test OTP enrollment | P1 [S769][S769] [S770][S770] [S771][S771] |
| `WM.APP.0272` Client-certificate authentication and issuance | certificate subject/fingerprint; issuer info | — | associate client certificate | issue client certificate; export selected credential artifact | P1 [S772][S772] [S773][S773] [S774][S774] |
| `WM.APP.0273` Sessions, revocation and user switching | active login sessions; session actor/client/time | — | — | disconnect session; switch user | P0 [S775][S775] [S776][S776] [S777][S777] |

#### Backup Configuration Files (`backup-config`)

**Reference implementation:** Typed config bundle manifest/digest and encrypted artifacts; provider backup hooks distinct from database data backups. [manifest][S048] [pinned official documentation][S778]

**Native proposal:** Read selected config; secret export and destination write grants; restore/apply separate elevation.

**Privilege:** Stream bounded archives; preserve modes/ownership; incremental provenance manifests.

**Safety:** cron and mailboxes dependency; backup scope depends on module hook, not documentation promise.

**Performance:** Restore original paths only after allowed-root and compatibility checks. Remote FTP is not a recommended secure transport. Reload hooks may disrupt services..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0274` Module-aware configuration backup inventory | eligible modules; hook-selected files; archive destination | — | — | — | P0 [S779][S779] [S780][S780] |
| `WM.APP.0275` Immediate configuration snapshots and remote destination | archive membership; size; result | — | — | backup selected modules to local/SSH/FTP file | P1 [S781][S781] [S780][S780] |
| `WM.APP.0276` Scheduled configuration backups | schedule; enabled state; notification destination | — | create/edit/delete schedule; set local/remote destination | — | P1 [S782][S782] [S783][S783] |
| `WM.APP.0277` Selective configuration restore and provider apply | selected files/modules; compatibility preview | — | — | restore selected module files; run provider post-restore action | P1 [S784][S784] [S780][S780] |

#### Change Language and Theme (`change-user`)

**Reference implementation:** Only scoped self-credential rotation maps to Broker/SDK; locale/theme remain Console/IDE preferences. [manifest][S049] [pinned official documentation][S785]

**Native proposal:** Self identity; policy controls credential change.

**Privilege:** No daemon polling.

**Safety:** Depends on acl/webmin; theme/localization explicitly excluded.

**Performance:** Do not expose global account policy through preference endpoint..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0305` Optional self-password rotation versus presentation preferences | self credential-change eligibility | — | change own password | — | P2 [S786][S786] [S787][S787] |

#### Webmin Help (`help`)

**Disposition:** Help/search is documentation UI, not an application capability. SDK capability documentation and Console/IDE contextual help can reuse the concept without a host collector. [source manifest][S050]

#### Webmin Servers Index (`servers`)

**Reference implementation:** SDK typed target registry and verified identity; orchestrator fleet groups and explicit discovery; no generic Perl RPC. [manifest][S051] [pinned official documentation][S788]

**Native proposal:** Target enrollment and credential delegation separate from read-only display.

**Privilege:** Reuse transports; bound concurrent handshakes/probes; report per-target partial failure.

**Safety:** Depends on mailboxes/cron; slow HTTP and fast TCP RPC are Webmin-specific.

**Performance:** Fast RPC opens extra TCP listeners and broad remote function authority. Do not inherit it or store reusable root passwords..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0278` Registered server and group catalogue | host; port; TLS flag; description; group; link/RPC mode | — | register/edit/delete server; set group | — | P0 [S789][S789] [S790][S790] [S791][S791] |
| `WM.APP.0279` Explicit LAN discovery and enrollment | discovered Webmin responders | — | configure discovery schedule/range | broadcast/scan configured network | P2 [S792][S792] [S793][S793] |
| `WM.APP.0280` Credentialed remote login and HTTP tunnel | remote session/link metadata | — | — | login; logout; proxy remote application | P2 [S794][S794] [S795][S795] [S796][S796] |
| `WM.APP.0281` Webmin RPC execution transport | slow/fast RPC capability; remote failure reason | — | set RPC mode | run remote Webmin calls and file transfer | P2 [S791][S791] |

#### Usermin Configuration (`usermin`)

**Reference implementation:** Broker service/config identity and per-user delegated capability; no Usermin web frontend control plane. [manifest][S052] [pinned official documentation][S797]

**Native proposal:** Usermin configuration root authority distinct from normal user session.

**Privilege:** Reuse generic service/config/cert collectors; do not duplicate telemetry providers.

**Safety:** Depends on webmin/acl; non-Windows manifest.

**Performance:** Usermin is a separate product/process despite bundled configuration module. Do not attribute Usermin-only mailbox/key features to Webmin core..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0302` Usermin daemon configuration and per-user module restrictions | Usermin version/config; user allow/deny rules; module ACLs | — | set user restrictions; set default/user module ACL; set config limits | — | P2 [S798][S798] [S799][S799] [S800][S800] [S801][S801] |
| `WM.APP.0303` Usermin certificates, sessions and identity boundaries | certificate public metadata; active sessions; auth policy | — | set TLS/auth policy | disconnect session; copy permitted certificate | P2 [S802][S802] [S803][S803] [S804][S804] [S805][S805] |
| `WM.APP.0304` Usermin module and service lifecycle | installed modules; update/start state | — | set boot policy | start; stop; restart; install/update/remove module | P2 [S806][S806] [S807][S807] [S808][S808] [S809][S809] [S810][S810] [S811][S811] [S812][S812] |

#### Webmin Configuration (`webmin`)

**Reference implementation:** Broker transport/auth configuration and certificate resources; capability/version negotiation; typed self-service maintenance through orchestrator. [manifest][S053] [pinned official documentation][S813]

**Native proposal:** Auth/transport config admin distinct from daemon lifecycle; certificate issuer/key use separate.

**Privilege:** Lazy cert parsing; no network or package install during inventory; bounded logs and caches.

**Safety:** Webmin source release 2.671; optional Net::SSLeay, PAM, OTP and ACME dependencies; module-specific metadata versions are not daemon versions.

**Performance:** No default listener. No anonymous privileged modules, dynamic Perl install or raw proxy/environment export. Protect own management continuity..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0282` Broker-relevant own-server version and config discovery | Webmin source/runtime version; configured transport/auth/log settings | Webmin running state | — | — | P0 [S814][S814] [S815][S815] |
| `WM.APP.0283` Listener binding, IP access and transport hardening | listen addresses/ports; allow/deny policy | — | set listener bindings; set client network policy | — | P0 [S816][S816] [S817][S817] |
| `WM.APP.0284` Authentication, lockout and session policy | auth backend; timeouts; password policy; blocked clients | — | set auth/session/lockout policy | clear selected login block | P1 [S818][S818] [S819][S819] [S820][S820] |
| `WM.APP.0285` MFA provider configuration | TOTP/Authy provider and external credential presence | — | set two-factor provider; set external provider credential ref | — | P1 [S821][S821] [S822][S822] |
| `WM.APP.0286` Own TLS protocol/cipher and trust settings | TLS policy; certificate/key/CA references | — | set protocols/ciphers; set chain/trust refs; set HTTPS enforcement | — | P1 [S823][S823] [S824][S824] |
| `WM.APP.0287` Certificate metadata and endpoint assignments | subject; SANs; issuer; expiry; fingerprint; per-IP/domain assignments | — | assign existing certificate to endpoint | — | P1 [S824][S824] [S825][S825] |
| `WM.APP.0288` Certificate generation, CSR, import and export | CSR/certificate metadata | — | set requested names/issuer fields | generate self-signed cert/key; create CSR; import issued cert/chain; download PEM/PKCS12 artifact | P1 [S826][S826] [S824][S824] [S827][S827] |
| `WM.APP.0289` ACME certificate issuance and renewal | renewal policy; challenge method; last result | — | set names/challenge/renewal policy | request certificate; renew certificate | P1 [S828][S828] [S824][S824] |
| `WM.APP.0290` Local CA and client-certificate trust | CA public metadata; trusted client issuer | — | set client CA policy | create CA; issue client certificate | P1 [S829][S829] [S830][S830] [S831][S831] |
| `WM.APP.0291` Audit logging and retention configuration | action/request log configuration; detail/retention settings | — | set logging policy; set retention and detail | — | P0 [S832][S832] [S833][S833] |
| `WM.APP.0292` Extension/module lifecycle and capability negotiation | installed modules; versions; module config/ownership | — | set module config; clone module config | install/update/export/remove module | P2 [S834][S834] [S835][S835] [S836][S836] [S815][S815] |
| `WM.APP.0293` Self-update, restart and startup control | update source/version; startup state | — | set update/start policy | upgrade Webmin; restart own service; enable boot | P2 [S837][S837] [S815][S815] [S838][S838] |
| `WM.APP.0294` Outbound proxy, download and mail configuration | proxy/sending endpoint metadata | — | set egress proxy; set mail transport refs | — | P2 [S839][S839] [S840][S840] |
| `WM.APP.0295` Trusted referrers and anonymous module access | referrer/anonymous policies | — | set allowed referrers; set anonymous module policy | — | P2 [S841][S841] [S842][S842] |

#### Scheduled Webmin Functions (`webmincron`)

**Reference implementation:** Webmin timed module/file/function/args jobs and miniserv reload. [manifest][S054]

**Native proposal:** Typed JobDefinition referencing registered action ID, structured args, schedule, principal and limits; orchestrator policy.

**Privilege:** Schedule grant plus action grant checked both at creation and execution.

**Safety:** Do not expose arbitrary Perl module/function invocation. Timezone, missed-run and revocation semantics must be explicit.

**Performance:** Persist next run and bounded history; prevent overlap and duplicate runs.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0296` Scheduled internal function inventory and timing | module/file/function/args; interval; cron/special schedule | — | — | — | P0 [S843][S843] |
| `WM.APP.0297` Scheduled function lifecycle and migration | schedule IDs; next-run policy | — | create/update/delete scheduled function; replace legacy root cron entry | — | P1 [S843][S843] |

#### Webmin Actions Log (`webminlog`)

**Reference implementation:** Broker immutable redacted audit events; SDK cursor pages; typed inverse config plans with current-generation preconditions. [manifest][S055] [pinned official documentation][S844]

**Native proposal:** Audit reader is separate from operator; rollback requires original object-specific write authority.

**Privilege:** Append-only bounded log segments; indexed actor/time/resource lookup; no unbounded all-actions page.

**Safety:** Detailed file-change logging is optional; some actions never capture file diffs.

**Performance:** Logs may contain SQL or secrets. Redact before storage; file rollback does not reverse external effects or SQL mutations..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0298` Audit search, per-session history and event detail | actor; client; module; time; session; action; recorded command/SQL/diffs | — | — | — | P0 [S845][S845] [S846][S846] [S847][S847] |
| `WM.APP.0299` Audit annotations and notification rules | annotation; notification metadata | — | append annotation; set notification rule | — | P1 [S848][S848] [S849][S849] |
| `WM.APP.0300` File-change rollback preview | captured old file/link contents; selected rollback files; diff | — | — | — | P1 [S848][S848] |
| `WM.APP.0301` Privileged inverse-file apply | rollback result | — | — | restore captured file/link; delete newly created file | P1 [S848][S848] |

### Boundary application daemons: backup, block exports, printing, NIS, PPTP, and TLS tunnels

#### Bacula Backup System (`bacula-backup`)

**Reference implementation:** Bacula/Bareos resource configs, bconsole text sessions, catalogue DBI SQL, service/init and backup/restore/media jobs. [manifest][S056]

**Native proposal:** Versioned Bacula console machine .api 2 status grammar where supported; fixed read-only catalogue queries; config AST; typed console command encoder or separate optional documented API adapter.

**Privilege:** Director console ACL and catalogue read role; config/service authority separate; file backup/restore capability scoped to clients/paths.

**Safety:** Config @| includes can execute code: never execute while parsing. Restore and media label/delete can destroy data. No universal JSON assumption or free-form console API.

**Performance:** Catalogue cursor pages; bounded job history and status sampling; stream artifacts; never open a console per UI row.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0306` Bacula/Bareos instance, daemon and catalogue identity | daemon type; version; Director/File/Storage config paths; catalogue backend | Director/File/Storage availability | — | — | P0 [S850][S850] [S011][S011] |
| `WM.APP.0307` Director and console credentials, endpoints and TLS | Director/Console resources; addresses; certificate refs | — | create/edit/delete Director/Console resource; set TLS/credential refs | — | P1 [S851][S851] [S852][S852] [S853][S853] |
| `WM.APP.0308` Backup clients and File Daemon configuration | client resources; FD options; retention; address | — | create/edit/delete client; set File Daemon config; set client TLS | — | P1 [S854][S854] [S855][S855] [S011][S011] |
| `WM.APP.0309` Storage endpoints and Storage Daemon configuration | storage resources; SD/Director relationship; TLS refs | — | create/edit/delete storage; set Storage Daemon config; set storage Director refs | — | P1 [S856][S856] [S857][S857] [S858][S858] [S859][S859] |
| `WM.APP.0310` Backup devices and media drive policy | device type; archive device; mount options | — | create/edit/delete device; set device policy | — | P1 [S860][S860] [S861][S861] |
| `WM.APP.0311` FileSets and include/exclude policy | FileSet entries; paths; selection/options | — | create/edit/delete FileSet; set include/exclude rules | — | P1 [S862][S862] [S863][S863] |
| `WM.APP.0312` Job definitions, levels and cross-resource relationships | Job name/type/level; client; FileSet; pool; storage; schedule | — | create/edit/delete job; set level and referenced resources | — | P1 [S864][S864] [S865][S865] |
| `WM.APP.0313` Schedules and backup groups | Bacula schedule definitions; node/group job mappings | — | create/edit/delete schedule; create/edit/delete group job; set group sync | — | P1 [S866][S866] [S867][S867] [S868][S868] [S869][S869] [S870][S870] |
| `WM.APP.0314` Pools, retention and volume catalogue | pool type; retention/recycle policy; volume records | — | create/edit/delete pool; set retention/recycle policy | — | P1 [S871][S871] [S872][S872] [S873][S873] |
| `WM.APP.0315` Director, client and storage running jobs | scheduled/running/completed jobs; files/bytes/status; client/storage status | job status refresh | — | — | P0 [S874][S874] [S875][S875] [S876][S876] [S011][S011] |
| `WM.APP.0316` Historical backup file tree and restore selection | job catalogue; path/file tree; file versions; selected restore paths | — | — | — | P1 [S877][S877] [S878][S878] [S879][S879] |
| `WM.APP.0317` Explicit backup run and cancellation | job submission/status/result | — | — | run selected backup job; cancel selected JobId | P1 [S880][S880] [S881][S881] |
| `WM.APP.0318` Restore jobs and target redirection | source job/files; destination client; restore path; storage; outcome | — | — | restore selected files to selected client/path | P1 [S882][S882] |
| `WM.APP.0319` Media label, mount and destructive volume removal | volume identity; pool; device; mount state | — | — | label volume; mount volume; delete selected volume records | P1 [S883][S883] [S884][S884] [S885][S885] |
| `WM.APP.0320` Bacula validation, daemon lifecycle and config backup | selected config backup membership; startup policy | daemon state | — | apply config; start/stop/restart daemons; set boot; backup config; restore config | P1 [S886][S886] [S887][S887] [S888][S888] [S889][S889] [S890][S890] [S891][S891] |

#### iSCSI Server (`iscsi-server`)

**Reference implementation:** Provider-specific bounded netbsd-iscsi config AST; join block backing identity and native service lifecycle; no claim of LIO configfs equivalence. [manifest][S057] [pinned official documentation][S892]

**Native proposal:** Read selected target config without CHAP secrets; root/storage authority for writes.

**Privilege:** Reuse block-device inventory; never read exported data blocks; bounded extent graph.

**Safety:** Manifest Linux/FreeBSD; reference executable iscsi-target. Documentation generic targetcli discussion does not identify this implementation.

**Performance:** Backing devices must not have conflicting local mounts/exports. Target restart can interrupt active initiators; no automatic reapply..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0321` NetBSD iSCSI extent discovery and backing identity | extents; backing path; offset/length; local block identity | — | create/edit/delete extent | — | P2 [S893][S893] [S894][S894] [S895][S895] |
| `WM.APP.0322` Combined target devices and dependency graph | extent combinations; RAID0-style concatenation; mirrors | — | create/edit/delete device combination | — | P1 [S896][S896] [S897][S897] |
| `WM.APP.0323` Export targets and authenticated access | target name; read-only flag; allowed networks; user names | — | create/edit/delete target; set read/write/network policy; set CHAP user | — | P1 [S898][S898] [S899][S899] [S900][S900] [S901][S901] |
| `WM.APP.0324` NetBSD target daemon options, lifecycle and backup | options; configured files; boot state | PID state | set server options | start; stop; restart; set boot; backup config; restore config | P1 [S902][S902] [S903][S903] [S904][S904] [S905][S905] [S906][S906] [S907][S907] |

#### iSCSI Target (`iscsi-target`)

**Reference implementation:** Provider-specific IET config AST and storage/service joins; typed apply only for supported IET version. [manifest][S058] [pinned official documentation][S908]

**Native proposal:** Root/storage authority; incoming/outgoing CHAP secret references.

**Privilege:** Read config only; no SCSI payload I/O; page targets/LUNs.

**Safety:** Linux-only manifest; ietadm required; numeric version readout not established in inspected module.

**Performance:** IET is not NetBSD target, TGT or Linux LIO. Authentication and network allow rules need joint preview; restarts can cut off mounted volumes..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0325` IET target and logical-unit configuration | IQN; LUN backing path; device relation | — | create/edit/delete target; set LUN mapping | — | P2 [S909][S909] [S910][S910] [S911][S911] |
| `WM.APP.0326` IET bidirectional CHAP and initiator access | global/target auth metadata; ordered allow rules | — | set incoming/outgoing credential refs; create/edit/delete/reorder initiator allow rule | — | P1 [S912][S912] [S913][S913] [S914][S914] [S915][S915] [S916][S916] |
| `WM.APP.0327` IET listener, protocol and timeout settings | server addresses; connection sizes/options; timeouts | — | set listener addresses; set protocol settings; set timeouts | — | P1 [S917][S917] [S918][S918] [S919][S919] |
| `WM.APP.0328` IET service lifecycle and boot policy | config/PID paths; boot setting | ietd state | — | start; stop; restart; set boot policy | P1 [S920][S920] [S921][S921] [S922][S922] [S923][S923] |

#### iSCSI TGTd (`iscsi-tgtd`)

**Reference implementation:** TGT tgtd/tgtadm/tgt-admin, tgtd.conf includes, target/LUN/auth/access blocks and process/init state. [manifest][S059]

**Native proposal:** Provider-specific TGT config AST; block identity joins; any direct local admin protocol adapter requires version pin; typed service apply.

**Privilege:** Root/storage authority; CHAP settings write-only.

**Safety:** Do not inherit synthesized init script killall -9. Refuse unsafe reload/delete with dependent initiators until explicit quiesce policy.

**Performance:** Cache includes and block graph; no payload reads; bound target entries.

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0329` TGT target, backing/direct LUN and write-cache model | target IQN; backing-store/direct-store; cache policy; includes | — | create/edit/delete target; set LUN mapping; set write-cache policy | — | P2 [S924][S924] [S925][S925] [S926][S926] |
| `WM.APP.0330` TGT CHAP and initiator restrictions | incoming/outgoing user names; allowed initiator IP/name | — | set CHAP credential refs; set initiator-address/name allowlist | — | P2 [S924][S924] |
| `WM.APP.0331` TGT config source and native lifecycle | config files; tgtd PID; boot state | service state | set supported typed directives | start; stop; restart/apply; set boot | P2 [S927][S927] [S928][S928] [S929][S929] [S930][S930] [S926][S926] |

#### Printer Administration (`lpadmin`)

**Reference implementation:** CUPS IPP/libcups public API for destinations/jobs, typed printer/queue/job operations; keep legacy printcap/lprng adapters distinct. [manifest][S060] [pinned official documentation][S931]

**Native proposal:** IPP authenticated job owner versus printer-admin policy; root only when provider requires it.

**Privilege:** Native IPP queries with requested attributes and bounded jobs; event subscription only when server advertises support.

**Safety:** Manifest includes Linux/macOS/BSD/legacy Unix; CUPS, LPRng, lpd and vendor backends differ. No modern CUPS guarantee from old documentation.

**Performance:** Spool content is private. Drivers/device URIs can execute code or write files. A submitted test page has physical effect and consumes resources..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0332` Print backend, printer, class and queue discovery | print backend; destinations; classes; default; device URI; queue metadata | scheduler/printer state | — | — | P0 [S932][S932] [S933][S933] [S934][S934] |
| `WM.APP.0333` Local and remote printer lifecycle | printer metadata; destination; driver/options | — | create/edit/delete printer; set device/IPP/SMB/LPD destination; set description/default/banner | — | P1 [S935][S935] [S936][S936] [S934][S934] |
| `WM.APP.0334` Printer acceptance, enable and maintenance reasons | accepting-requests flag; printing-enabled flag; reason | — | accept/reject jobs; enable/disable printing; set reason | — | P1 [S935][S935] [S934][S934] |
| `WM.APP.0335` Print jobs, ownership and private spool data | job ID; owner; size; state; selected spool data | queue refresh | — | — | P1 [S937][S937] [S938][S938] [S934][S934] |
| `WM.APP.0336` Selected and bulk print job cancellation | selected owner/job; cancel preview | — | — | cancel selected job; cancel all permitted jobs | P1 [S937][S937] [S939][S939] [S934][S934] |
| `WM.APP.0337` Physical test-page submission | test job result | — | — | print built-in test page; print uploaded file | P1 [S940][S940] [S941][S941] |
| `WM.APP.0338` Print scheduler lifecycle and remote printer propagation | scheduler state; cluster target list | — | set remote printer copies | start/stop/restart scheduler; copy/delete printer config on selected peers | P1 [S942][S942] [S943][S943] [S944][S944] [S945][S945] [S946][S946] [S947][S947] |

#### NIS Client and Server (`nis`)

**Reference implementation:** Read bounded source maps and local identity/service/RPC relations; typed map edits/rebuild with explicit propagation job; no arbitrary Makefile target. [manifest][S061] [pinned official documentation][S948]

**Native proposal:** NIS/server config authority; map data and password hashes separately protected.

**Privilege:** Map-order/version-aware pages; bound RPC calls; parse only configured sources.

**Safety:** Manifest Linux variants/Solaris/AIX; backend feature differences are real. ypserv/ypbind presence and status, not uniform version API.

**Performance:** NIS does not provide modern authenticated encryption. Password maps are secrets; NIS+ is explicitly unsupported. Rebuild may propagate across fleet..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0339` NIS instance, client binding and master/secondary role | NIS domain; bound servers; master/secondary; source directories; map names | ypbind/ypserv state | set client binding/domain; set server role; set boot policy | — | P2 [S949][S949] [S950][S950] [S951][S951] [S952][S952] |
| `WM.APP.0340` NIS Unix user and shadow map records | redacted user metadata; UID/GID; expiry | — | create/edit/delete NIS user; set password/expiry | — | P1 [S953][S953] [S954][S954] |
| `WM.APP.0341` NIS groups, netgroups and host identity maps | groups/members; netgroups; hosts; ethers; netmasks; networks | — | create/edit/delete group; set netgroup; set host/ether/network/netmask record | — | P1 [S955][S955] [S956][S956] [S957][S957] [S958][S958] [S959][S959] [S960][S960] |
| `WM.APP.0342` NIS service, protocol, RPC and mail alias maps | service/protocol/RPC/alias entries | — | create/edit/delete service/protocol/RPC/alias record | — | P1 [S961][S961] [S962][S962] [S963][S963] [S964][S964] |
| `WM.APP.0343` NIS client lookup order and server map publication | nsswitch order; selected maps; master source file refs; slave list | — | set lookup source order; select maps; set source refs/slave list | rebuild maps; push maps to secondaries; initialize secondary | P1 [S965][S965] [S966][S966] [S967][S967] [S951][S951] |
| `WM.APP.0344` NIS ordered client and map security | securenets; per-client/map rules; trusted-port/mangle policy | — | set client allow rules; set ordered map restrictions | — | P1 [S968][S968] [S952][S952] |
| `WM.APP.0345` NIS config backup restore | NIS source/config file membership | — | — | backup config/maps selected by hook; restore and apply | P1 [S969][S969] |

#### PPTP VPN Server (`pptp-server`)

**Reference implementation:** Read-only legacy VPN provider with native process/interface joins; typed account/config/disconnect only by explicit legacy policy. [manifest][S062] [pinned official documentation][S970]

**Native proposal:** Secret-free config/log read; PPP credentials and session termination authority separate.

**Privilege:** Incremental log offsets; reuse process/network snapshots; bound session history.

**Safety:** Linux/FreeBSD manifest; pptpd -v; source apply stops/restarts daemon; PPP options apply to new sessions.

**Performance:** PPTP has known security weaknesses. Do not present as secure default or auto-create new deployments; prefer migration evidence..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0346` PPTP legacy VPN instance and address configuration | pptpd version; IP pools; listen settings | pptpd state | set local/remote address ranges; set daemon options | — | P2 [S971][S971] [S972][S972] |
| `WM.APP.0347` PPP authentication, accounts and options | account names; client/server address scope; auth/MPPE policy | — | create/edit/delete PPP secret; set PPP/auth options | — | P1 [S973][S973] [S974][S974] [S975][S975] |
| `WM.APP.0348` Active PPTP/PPP session relationship and disconnect | PPTP/PPP PID; user; client/local/peer IP; interface; start time | session refresh | — | disconnect selected connection | P1 [S976][S976] [S977][S977] [S972][S972] |
| `WM.APP.0349` PPTP daemon apply and backup restore | config/PPP backup files | daemon state | — | start; stop; apply restart; backup config; restore config | P1 [S978][S978] [S979][S979] [S980][S980] [S981][S981] |

#### SSL Tunnels (`stunnel`)

**Reference implementation:** Lossless tunnel/listener/certificate/target graph; modern stunnel config provider separated from inetd compatibility; native TLS health. [manifest][S063] [pinned official documentation][S982]

**Native proposal:** Config/service authority; certificate use separate from private-key export.

**Privilege:** Reuse listener/config graph; bounded TLS handshake to explicit endpoint.

**Safety:** Non-Windows manifest; inetd/xinetd dependency discovered at runtime; version and config formats vary.

**Performance:** Never inherit arbitrary inetd executable/args as safe tunnel configuration. Validate remote peer, trust roots and cleartext leg; avoid old SSL defaults..

| ID / feature | View | Observe | Configure | Mutate | Priority / source |
| --- | --- | --- | --- | --- | --- |
| `WM.APP.0350` TLS tunnel, super-server and certificate topology | inetd/xinetd entries; listen port; enabled state; remote target; certificate ref; mode | — | create/edit/delete tunnel; enable/disable; set TLS direction/target | — | P1 [S983][S983] [S984][S984] [S985][S985] |
| `WM.APP.0351` Stunnel executable, credentials and endpoint scope | version; program/args; certificate/key refs | — | set certificate reference; set approved server program reference | — | P1 [S986][S986] [S983][S983] [S985][S985] |
| `WM.APP.0352` TLS tunnel apply and configuration backup | referenced config files; port clashes | — | — | apply inetd/xinetd changes; backup config; restore config | P1 [S987][S987] [S988][S988] [S985][S985] |

## Source details that change architectural conclusions

1. **Current modules differ from old lists.** Nginx, Kea, and SQLite are in the pinned core tree. Nginx and Kea official pages describe their 2026 surfaces. Treat local installations as capability-discovered, not as a hard-coded historical list.
2. **Database configuration backup exists, but data backup is separate.** The older configuration-backup page says database modules cannot participate. Current MySQL `backup_config.pl` returns daemon configuration files; PostgreSQL returns its selected `pg_hba` file. Logical dump/import/restore remains a separate data operation. [older documentation][S989] [MySQL config hook][S292] [PostgreSQL config hook][S402]
3. **Exim is not a full independent UI by implication.** The helper exposes alias/domain file functions, but a feature catalogue must not attribute a third-party Exim panel or Virtualmin domain lifecycle to it.
4. **Apache handler names are not universal feature promises.** The source has PHP value/flag handlers, while `mod_perl.pl` explicitly supplies no directives. A handler stub and a loaded Apache module are not proof of editable directives. [PHP handler][S097] [mod_perl placeholder][S990]
5. **Kea runtime is not a universal database dashboard.** The module replays memfile CSV updates and reports subnet-linked counts. SQL lease backends are not equivalent. Its “statistics” view counts lease-file records; it is not a complete Kea control-agent statistics collector. Journal output is another conditional source. [runtime page][S194] [lease and journal code][S186]
6. **ISC DHCP lease deletion is disruptive file mutation.** Source removes selected lease-file ranges and restarts dhcpd. That is not a safe client lease-revocation API. [lease deletion][S153]
7. **A monitor's “up” value can hide missing evidence.** The sensor handler returns up in some missing-tool/missing-sensor paths. Broker must retain unavailable/unknown states rather than copy this behavior. [sensor handler][S727]
8. **Certificate monitoring is not a complete trust audit.** Source obtains a PEM certificate, checks dates, and optionally matches names. A native TLS health provider should use proper SAN/hostname/chain verification and explicit trust roots rather than claim cryptographic trust from an expiry check. [certificate handler][S733]
9. **iSCSI names identify different implementations.** `iscsi-server` is netbsd-iscsi, `iscsi-target` is IET/iscsitarget, and `iscsi-tgtd` is TGT. The official iSCSI Server article later discusses generic `targetcli`, but that does not turn the module into Linux LIO support. [NetBSD target manifest][S057] [IET manifest][S058] [TGT manifest][S059] [mixed-scope documentation][S991]
10. **Bacula console output has a machine mode, not one universal JSON contract.** Official 9.0 documentation describes `.api 2` with explicit time/item/object separators and `.status` key/value output. The inspected Webmin adapter still parses human console tables and prompts. A direct versioned console-protocol adapter or explicit optional API adapter is a proposal; it must not assume every edition/version has JSON. [machine-mode manual][S992] [current Webmin console code][S011]
11. **Bacula configuration is executable in places.** The current parser can run `@|` include commands. Passive Broker config discovery must never do so. Report dynamic include provenance as unresolved and require a separate trusted action if the operator needs expansion. [dynamic include parser][S993]
12. **CUPS already has a public typed alternative to shell scraping.** Webmin's CUPS backend parses `lpstat/lpq` and runs administration tools. The native CUPS API supports destination and job operations, and IPP requests preserve typed attributes. Native collection should use that API/protocol instead. [Webmin backend][S934] [CUPS public API][S994]
13. **Legacy does not imply recommended.** NIS lacks modern authenticated encryption; PPTP has known security weaknesses. Catalogue existing deployments and migration/remediation needs, but do not auto-provision these as a secure default. Old stunnel/FTP/SSL prose is historical, not a current security recommendation. [NIS docs][S995] [PPTP warnings][S996] [historical tunnel docs][S997]

### Monitoring coverage checklist

All **55** source monitor handlers were inspected for purpose and native/command/module dependencies. Each has a separate feature row above and a JSONL record:

`alive`, `apache`, `bind8`, `change`, `consume`, `dhcpd`, `dns`, `dovecot`, `du`, `exec`, `fail2ban`, `file`, `firewalld`, `ftp`, `hostsentry`, `http`, `iface`, `imap`, `inetd`, `init`, `ldap`, `load`, `mailq`, `mailserver`, `memory`, `mon`, `mysql`, `nfs`, `oldfile`, `phpini`, `ping`, `portsentry`, `postfix`, `postgresql`, `proc`, `proftpd`, `qmailadmin`, `query`, `raid`, `reboot`, `rssh`, `samba`, `sendmail`, `sensors`, `slapd`, `smtp`, `space`, `squid`, `sshd`, `sslcert`, `tcp`, `traffic`, `usermin`, `webmin`, `xinetd`.

Availability is conditional. The `query` handler offers DBI MySQL, MariaDB, PostgreSQL, and Oracle drivers; that does **not** imply a core Oracle administration module. The `rssh` and `exec` handlers execute commands. The mail round-trip monitor sends mail and expects a reply. These require explicit active-action policy, not ambient observe permission. [query handler][S684] [SSH handler][S724] [command handler][S685] [round-trip mail handler][S708]

The source differentiates up, down, unavailable/not installed, timeout, and remote Webmin failure. A probe runner, a network endpoint being probed, and a remediation execution target are distinct entities. Remote checks must not silently make the probed endpoint the execution target. The current documentation spells out this distinction. [execution-placement documentation][S998]

## Native implementation options and API stability

Everything in this section is **proposed**. The current Broker/SDK does not acquire these application mutations, SQL consoles, file writes, watchers, or package writes merely because they appear in this catalogue. Existing Linux systemd actions and existing read-only process/host/network/identity/service/filesystem/package collectors remain the starting point. Darwin launchd is still read-only with partial/deprecated public ServiceManagement coverage.

| Domain | Recommended native read path | Explicit change path | Stability and OS boundary |
| --- | --- | --- | --- |
| Common application discovery | Existing process/service/listener/package records joined to explicitly allowed configuration roots; bounded format-specific parsers | Typed application registration and config-root grant | No command-output telemetry, environment capture, global home scan, or implicit endpoint probe. Package version, binary version, daemon version, and observed protocol version are separate evidence. |
| Apache | Config/include AST, loaded-config declarations, service/process/listener identity, selected log files; optional explicitly configured status endpoint | Fixed-path/argv `httpd -t` validator followed by typed graceful service apply | Official Apache describes `-t`, `-M`, `-v/-V`, and graceful controls. Parsing those commands is not proposed as default telemetry. Validator execution can load modules and is privileged. [Apache control manual][S999] |
| Nginx | Lossless config/include/server/location AST and native service identity; no Nginx Plus API assumption | Validated typed config plan; graceful reload via owned service/master identity | Nginx HUP validates/open resources and preserves old workers if apply fails. Broker must observe actual resulting generation, not assume signal delivery equals success. [Nginx control manual][S1000] |
| BIND / ISC DHCP / Kea | Named/zone/DHCP ASTs; bounded lease-log/CSV replay; DNS wire queries only with explicit target permission; native journal on Linux | Typed zone/reservation/pool actions; daemon-specific fixed validator; typed reload or versioned direct control protocol | DNS serial wraps, dynamic zone journals, Kea SQL/memfile backends, and JSON comments need provider-specific handling. RNDC/Kea socket adapters require exact supported protocol/version, not a guessed stable ABI. |
| MySQL / MariaDB | Native database protocol, fixed metadata queries, read-only credential grants, connection/server identity, prepared row reads | Typed DDL/DML/role/binlog operations; version-matched logical dump/import action when explicitly authorized | DBI/CLI fallback in Webmin is evidence of source behavior, not a Broker convention. No unbounded SQL, UDF/plugin installation, file access, global grants, or arbitrary server variable writes through a generic map. |
| PostgreSQL | Native protocol driver or reviewed libpq binding; fixed catalogue queries; bounded cursors and privilege-preserving row reads | Typed schema/role/row/connection actions; explicit backup/restore artifact jobs | A dispatched cancel is not proof the query stopped. Current libpq documents a dedicated cancellable connection and warns about older unencrypted cancellation methods. Chosen Go/native driver must preserve configured TLS and correct cancellation semantics. [PostgreSQL cancellation contract][S1001] |
| SQLite | Native SQLite API/binding, read-only open, allowed-root/descriptor policy, schema inspection, stable row identities, bounded fetch | Prepared typed row/schema operations and backup API; authorizer plus resource limits; interrupt/progress cancellation | The inspected Webmin code already implements valuable path, Unix-user, authorizer, row/value/byte and SQL-write boundaries. Its secure-open version guard is source policy, not a universal guarantee for all bindings. Native authorizer must remain active through reprepare/step. [SQLite authorizer contract][S1002] |
| LDAP / OpenLDAP | LDAPv3 over verified TLS/ldapi, paged bounded search, schema and attribute-level grants; explicit local config model | Typed Add/Modify/Delete/ModifyDN and constrained LDIF plans; local schema/ACL changes with staged validation | LDAP object rights, bind identity, local root/config rights, and service lifecycle rights are distinct. Never dump passwords or arbitrary subtrees by default. |
| Mail / FTP / proxy / Samba / PHP | Format-specific config readers, service/listener identity, bounded queue/session/log metadata; use a public protocol/API only where it supplies the needed facts | Named map/route/share/user/queue/pool actions; fixed trusted validator/apply; password write-only handles | Do not scrape human CLI output for telemetry. Postfix queues, Samba internal APIs, PHP extension loading, and mail delivery hooks require their own versioned providers. Do not substitute HTTP health for full application state. |
| SSH | Server/client config AST, public-key metadata, process/socket-unit/service relations, explicit login audit view | Staged typed changes with `sshd -t` / `-T` validation as available, then lockout-safe reload | OpenSSH documents test/effective-config modes and HUP. Webmin also knows other SSH implementations; do not apply OpenSSH-specific assumptions universally. [OpenSSH manual][S1003] |
| Certificates / ACME | Native PEM/DER and x509 parsing with public metadata, secret key handles, explicitly authorized endpoint TLS verification | Typed CSR/issue/import/renew/assign operations; native audited ACME client if selected | No key export by default, no implicit DNS or webroot mutation, no external account registration during discovery. ACME challenge authority, issuance authority, and service apply rights differ. |
| Bacula / Bareos | Bounded config AST without command includes; fixed read-only catalogue queries; versioned console machine-status protocol where supported | Typed backup/restore/cancel/media/config operations with exact console-command encoding or explicitly installed documented API adapter | Catalogue schema and console protocol are versioned, not public Go ABI guarantees. The target's Director ACL limits commands and client/FileSet/path scope. No generic bconsole or shell endpoint. |
| netbsd-iscsi | Bounded targets/auths parser; extent-device-target graph; native process/service state and backing block identity | Typed extent/device/target/auth plan and explicit restart | Linux/FreeBSD manifest does not prove modern kernel compatibility. No session/transport API was established by the inspected Webmin code; do not manufacture active-session telemetry from generic iSCSI documentation. |
| IET/iscsitarget | Bounded ietd.conf and allow-file parser, local storage/service relations | Typed LUN/auth/listener/timeouts and owned daemon restart | Linux-only reference. Presence of `ietadm` is an installation check, not proof of stable direct administration ABI. A direct IET control adapter must be separately version-pinned. |
| TGT | Bounded included config parser, target/backing/direct LUN and CHAP/initiator graph; owned service/process | Typed config plan and explicit service apply; reviewed versioned local administration transport only if needed | Not LIO. Reject Webmin-style synthesized `killall -9` fallback and unsafe target removal while backing storage is in use. Source-visible config operations are not a full target session manager. |
| CUPS / printing | Native IPP or libcups destinations/jobs with requested attributes, credential-scoped connection, bounded lists | Typed queue accept/reject/enable/disable, cancel, printer policy and explicit test-page submission | Public API exists on systems with CUPS, including macOS environments; that is an option, not Broker runtime support proof. Legacy lpd/LPRng/Solaris/AIX backends remain distinct. [CUPS API manual][S994] |
| NIS / PPTP / stunnel | Explicit legacy config/native service/process/interface relations, redacted identity maps, certificate topology | Typed bounded remediation for existing deployments; separate trusted map rebuild and quiesced apply | No secure-default claim, arbitrary Makefile/program/args, or NIS+ support. Modern stunnel section configuration must not be conflated with legacy inetd/xinetd entries. |
| Tools / reports / transfers | Existing scoped filesystem reads; metadata-first runtime/package inventories; native protocol health; bounded analytics | Descriptor-relative typed file/artifact operations, named jobs and approved egress; report generation only by request | No shell/PTY/SQL bypass. Frontend file editors, terminal emulators, HTML report assets and themes are not copied. |

When no stable native interface is established for a requested field, publish the exact capability limit and provenance. Continue serving the supported configuration/service facts. Do not add a hidden CLI scrape, remote shell, fake empty collection, unreviewed dynamic plugin, or new waiver to fill the gap.

### Configuration planning, not a general text editor

Use a small provider per real configuration format. Preserve comments, unknown directives, include order, ownership and newline style. Retain opaque syntax without interpreting it as a supported typed option. Kea's current comment-losing serialization is a reason to improve the native plan, not a pattern to copy.

A typed configuration plan contains an allowlisted operation, target instance, scope ID, expected source identity/digests, desired typed values, affected includes, secret references, validation steps, service apply need, and impact preview. It must never accept an arbitrary filesystem path, executable, shell string, include command, SQL script, or daemon option map merely to approximate full Webmin editing.

Stage the exact resulting files in a provider-owned temporary area with bounded storage. Run any permitted daemon validator with fixed executable identity and generated argument vector, not a shell. Keep environment minimal and credentials out of argv/logs. Validate multi-file relationships as a set. Commit only if every source precondition still matches. Preserve mode/owner/security metadata and fsync/rename semantics where the platform supports them. Report partial commit rather than pretend a set of separate renames is universally atomic.

Apply/reload is a separate explicit step and receipt. Syntax acceptance is not application health. If runtime health worsens, offer a new inverse plan against the current generation; do not silently rewrite live configuration or restart unrelated services.

## Proposed data entities and relationships

| Entity | Required identity and useful information | Relationships |
| --- | --- | --- |
| ApplicationInstance | Host identity, provider ID, native instance key, provider epoch, observed time, daemon/version evidence, availability and visibility reason | Owns config graph and endpoints; links to existing ServiceInstance, ProcessIdentity, PackageInstallation and OS principal. |
| ProviderCapability | Provider/schema version, OS support evidence, supported view/observe/configure/mutate operations, required grants, limits and partial fields | Belongs to instance and authenticated authority; SDK reconstructs typed capability state. |
| ConfigDocument | Allowed root/descriptor identity, file identity, digest, syntax version, includes, owner/mode, secret-field classification | Contains ConfigScope nodes; include edges carry source/line provenance and conditional/dynamic state. |
| ConfigScope | Provider-specific stable key and typed kind: virtual host, location, DNS view/zone, pool, share, PHP pool, mail map or tunnel | Parent/child inheritance, directive ownership, service/apply dependency and tenant ownership. |
| Listener / RemoteEndpoint | Address, port/protocol, local socket identity, TLS name, explicit egress authorization and trust policy | Links app to OS sockets, dependent backend and CertificateRef. Local observer and remote target remain separate. |
| CertificateRef / SecretRef | Public certificate subject/SAN/issuer/fingerprint/validity; secret handle, allowed use, rotation generation and export policy | References service endpoints and config fields; key bytes never appear in normal snapshots or audit. |
| DatabaseServer / Database / SchemaObject | Server incarnation and authenticated principal, database/schema/object name and stable native object ID where available | Owns typed column/index/view/role relationships. Row content and role administration have separate grants. |
| RowIdentity / QueryPage | Provider/server generation, table identity, unique key, typed cell values, snapshot/cursor token, truncation and expiry | Reusable only within its authority and snapshot; no naked integer row offsets as mutation authority. |
| MailQueueEntry / ClientSession / Lease | Native ID plus instance generation, state, timestamps, redacted actor/address mapping and provenance | Queue/body, session/content, and lease/reservation links are optional and separately authorized. |
| BackupDefinition / BackupRun / Artifact | Definition digest, client/FileSet/pool/storage/schedule, native JobId/incarnation, status, bytes/files/errors and output digest | RestorePlan links source run/artifact to destination host/client/root and overwrite policy. |
| BlockExport / BackingExtent | Provider-specific IQN/target/LUN, backing file/block identity, offset/size, read-only/cache state, initiator policy | Links to existing block/mount/LVM/RAID graph; detect conflicting writable consumers without opening data blocks. |
| Printer / PrintJob | Scheduler identity, destination URI with credential redaction, printer state, job ID/owner/incarnation, physical-effect status | Links queue policy, requested cancellation, remote printer and explicit test-page job. |
| HealthDefinition / HealthObservation | Predicate ID/schema, observer, target, interval policy, threshold, result, reason, measurement provenance and freshness | Orchestrator owns schedule/incidents/remediation; Broker owns bounded local/protocol evidence. |
| Principal / Role / Delegation / Session | Authenticated actor, OS identity binding, issued authority, object/path/target scope, expiry, policy revision and revocation | Audit retains original actor plus delegated executor; never use display/module visibility as authorization. |
| ConfigPlan / Validation / ApplyReceipt | Plan ID/digest, preconditions, exact typed changes, validator result, apply operation ID, observed resulting generation and rollback availability | References audit, config documents, service identities and artifacts. |
| Job / AuditEvent | Stable operation ID, actor/authority, target, lifecycle state, deadline, cancellation reason, effect certainty, result and sequence | Immutable event stream with bounded retention; user annotation is a linked event, not history rewrite. |

Avoid one giant generic “manage service” schema. Keep reusable identity, capability, plan, job and audit envelopes, but model DNS RRsets, LDAP DNs, SQL roles, block LUNs, mail queue entries and printer jobs as distinct typed resources.

## Observation, continuity, cancellation, and performance contract

### Snapshots and updates

* Every application snapshot carries host/session authority, provider epoch, source generation, observation time, completeness, per-field errors and capability revision. A running process is not proof that a database authenticated, a listener accepted TLS, or mail delivery completed.
* SDK reconstruction must detect sequence gaps, provider restarts, permission changes, source replacement and reconnect. It must keep last-known state marked stale until a fresh baseline completes. No GUI reconnect should trigger a fresh full-system or private-data scan.
* Config changes use native filesystem notifications where available: inotify on Linux and appropriate kqueue/FSEvents facilities on Darwin/BSD. Watch include roots and changed path identities, not only an old file descriptor. Overflow, truncation, replacement and missing events require an explicit resync marker. Watches are proposals; no watch API is enabled by this research.
* Lease state can expire without a file write. Re-evaluate expiry using monotonic scheduling plus recorded wall-clock lease timestamps. DNS serial arithmetic wraps. Database server restarts invalidate sessions/cursors. Process IDs, queue IDs, print IDs and Bacula JobIds need instance-incarnation context.
* Log records carry source identity, inode/generation, offset/cursor and rotation/truncation markers. Bound read-ahead and payload length. Do not concatenate whole logs or expose mail bodies, passwords, TLS keys or application environment values through generic log links.
* Loss is explicit. Bounded subscriber queues may coalesce replaceable state, but must not drop job/audit terminal results silently. Use the existing ordered-drain/backpressure design rather than buffering an unbounded second application stream.

### Cancellation and reconnect

* Cancelling a read/subscription ends that read and releases handles. It must not stop the observed daemon or undo an accepted configuration action.
* Long-running backup, restore, report, transfer and database operations use durable Job IDs. Consumer disconnect does not implicitly kill them. Cancellation requires a named job/action grant and reports requested, acknowledged, completed, too-late, partially-effective, or unknown outcome distinctly.
* A cancelled database request may have committed before cancellation arrived. A sent cancel is not proof of rollback. Native PostgreSQL cancellation explicitly documents this uncertainty. SQLite needs a progress/interrupt deadline in addition to lock wait and result caps.
* Cancelling a transfer records whether a partial artifact exists and whether publication occurred. Cancelling print or tape work cannot reverse pages already printed or media already changed. No automatic retry after transport loss for irreversible actions.
* Reconnect queries the operation receipt by principal/target/idempotency key. It never replays a shell string, SQL script, queue flush, message send, restore, media label or printer test merely because the previous response was lost.

### Native performance design

* Reuse the existing process/service/network/package snapshots and stable joins. Do not launch one process per application, virtual host, queue entry, log row or UI tab.
* Cache bounded parsed config/include graphs by native identity and digest. Parse changed documents only. Retain a total document/byte/include-depth budget and report excluded fragments.
* Use credential- and target-scoped database/protocol pools with bounded concurrency and idle lifetime. Push filters and keyset/cursor pagination to the server. Avoid full-table counts or per-row metadata queries on every page.
* Replay append-style DHCP/Kea logs incrementally and share one indexed result among active-lease, pool-count and summary views. Detect compaction/replacement and rebuild within a cap.
* Keep secret values out of shared caches. Cache only public certificate metadata and secret handle generations. Enforce page/row/column/value/MIME nesting/decoded-byte/archive expansion/time limits before allocating unbounded results.
* Separate lightweight status collection from expensive report generation, content reading, network probes and backup jobs. Schedules use jitter, per-target budgets, overlap policy and fleet concurrency caps; UI refresh is never a privileged scheduler.
* Implementation acceptance needs main-agent runtime proof per provider/OS, measured first snapshot, steady-state cost, allocations, cancellation, queue pressure and data-loss behavior. No benchmarks or performance claims were produced by this source-research task.

## Authorization, audit, idempotency, and recovery

### Authority must be narrower than root

Webmin documentation explicitly warns that restricted users still rely on root-powered modules and that a small ACL mistake can grant arbitrary file/command access. Broker should retain the useful object-level delegation idea, not that broad execution model. [delegation warning][S1004]

Separate grants for application metadata, active probes, private content, configuration planning, commit, service apply, account/role administration, queue/session termination, secret use, secret export, backup/restore, artifact transfer, job cancellation, policy administration, fleet enrollment and audit reading. Enforce grant intersections server-side for every object and operation. A delegated operator cannot grant authority that the operator does not possess.

Authorization must bind actor, executor, host identity, instance generation, resource scope, expected plan hash and current policy revision. Re-check at job start and privileged effect. Revoked or expired credentials stop new effects; do not silently keep scheduled actions alive under an old cached root session. Existing authorization/privilege facilities should return clear denial or unsupported capability, not trigger a new elevation bypass.

Read permission is not universal. Database rows, mailbox bodies, print spools, proxy reports, client addresses, LDAP private attributes, password hashes and backup file paths can all be sensitive. Do not collect them merely to populate a service detail view.

### Mutation protocol

1. Discover supported provider capabilities and current generation without side effects.
2. Build a typed plan, compute affected resource graph, redact secrets, and present impact/privilege/rollback limits.
3. Validate exact staged result through the permitted native parser/validator and capture bounded diagnostics.
4. Re-check authority and expected source identities/digests. Reject conflicts instead of overwriting an external administrator's change.
5. Commit supported writes with preserved metadata. Record actual partial effects if any step fails.
6. Apply/reload only when requested and authorized. Observe resulting service/application state independently.
7. Return a durable receipt with success/failure/unknown effect, resulting generation, audit link and available inverse plan.

An idempotency key is scoped to actor, target instance, typed operation and plan digest. Reusing it with different inputs fails. Completed receipts survive reconnect within bounded retention. Setting a desired configuration can be idempotent; sending mail, purging queue/logs, killing a session, labelling media, running backup/restore or printing a page is not automatically idempotent.

### Rollback is an inverse plan, not a promise

Webmin's action rollback recreates/removes/restores files and links. It does not reverse SQL, remote mail delivery, printed pages, changed tape contents, restarted sessions or other external effects. Configuration backup restores original paths and may call provider reload hooks. Both are valuable references, but neither is a universal transaction. [file rollback][S848] [configuration restore][S784]

Store bounded encrypted preimages only when authorized. Record original and resulting digests, mode/owner/labels, source identity, native provider version and affected service. A rollback must match the currently expected postimage or become a conflict-resolution plan. Back up database data with provider-consistent facilities, not by copying a live database file or assuming a config tarball contains its contents. Bacula restore, SQLite online backup, logical database restore and configuration restore are different workflows.

### Audit design

Record actor and delegated executor, operation/schema, target identity, authority/policy revision, plan digest, validation result, apply/cancel state, effect certainty and redacted outcome. Persist before/after references without plaintext secrets, SQL cell values, private key bytes or environment dumps. Append-only event sequence and bounded indexed retention are preferable to searching an unbounded text file. User annotations and notifications are linked records; they never replace original audit facts.

## Ownership and prioritized improvements

| Priority | Deliverable | Owner / dependency | Completion condition |
| --- | --- | --- | --- |
| P0 | Application identity/capability/config provenance model | Broker typed collectors; SDK reconstruction; Console/IDE readers | Host/service/process/package/config links preserve source, version, partial visibility and no new implicit authority. |
| P0 | Scoped public config, certificate, queue/session/lease metadata | Broker; SDK bounded pages | No private bodies/hashes/keys by default; explicit missing/denied/unsupported states; no telemetry CLI. |
| P0 | Safe config plan, validator receipt, explicit apply and lockout guard | Broker privilege/action layer | Expected-generation checks, fixed validator argv, preserved unknown syntax, no shell/file escape, separate apply observation. |
| P0 | Durable job/audit/cancel semantics | Broker job receipts; SDK continuity; orchestrator policy | Reconnect never replays effects; terminal results drain in order; audit redacts before persistence. |
| P0 | Health-state separation and observer/target/executor identity | Broker evidence; SDK state; orchestrator incidents | Missing collector/permission/timeout is not target-down; no automatic remote command remediation. |
| P1 | Apache/Nginx/SSH/DNS/Kea first-class typed read models | Broker provider packages, no frontend dependency | Complete scoped relationships and explicit capability/OS/version limits with native-source runtime proof. |
| P1 | Mail routing, FTP/proxy, LDAP, SQL metadata and share configuration plans | Broker typed providers; SDK ergonomic typed clients | Narrow resource actions preserve provider semantics, secrets, data privileges and version-specific validation. |
| P1 | CUPS IPP, backup run/history and safe target/storage topology | Broker native/protocol providers; orchestrator jobs | No human CLI telemetry, no data-block reads, private spool/backup data separate, destructive media/storage actions require explicit plans. |
| P1 | Bounded reports, artifacts and controlled configuration snapshots | Broker streaming artifacts; orchestrator retention; SDK consumers | Digest/provenance, quotas, archive safety, cancellation and original-path restore restrictions are explicit. |
| P2 | Specialized legacy services and optional integrations | Capability-gated providers; orchestrator migration/remediation | Existing NIS/PPTP/old iSCSI environments are observable without recommending insecure new deployments. |
| P2 | Raw terminal/SQL/custom command/reference file-editor demand | Separate product decision; replace common needs with typed actions | No arbitrary command, script, SQL or filesystem escape is added to Broker/SDK under a “management” label. |
| P2 | GUI affordances and operator workflow composition | Console now; future IDE; orchestrator for fleet | Same typed capabilities, plans, jobs and audit; no Webmin frontend, theme, JS terminal or HTML report code imported. |

The proposed home fields in JSONL name consumers, not duplicated implementations. Broker owns collection, local identity/authority, resource policy and typed effects. SDK owns transport, cancellation/reconstruction and typed ergonomics. Console and the future IDE own views, local target defaults, selection, diffs and confirmations. Orchestrator owns fleet inventory, schedules, incident policy, rollout budgets and multi-target approval—not a second low-level root execution channel.

## Handoff and coverage limits

All assigned module categories have an explicit disposition; all eight additional daemon boundaries have deep action/API/safety coverage. No third-party modules, Virtualmin/Cloudmin commercial workflows, or entire Usermin applications were silently counted as core. Source inspection cannot establish real runtime compatibility, current installed versions, effective privilege, live service health or performance. Main integration should perform only the targeted verification appropriate to any subsequently approved implementation; this research made no application or system changes.

## Source index

References resolve to pinned source/official documentation wherever available. Current native API manuals are explicitly identified above and were read on the research date.

[S001]: https://github.com/webmin/webmin/tree/42d340c8210d7db97d44f7d31b607758cead2552
[S002]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/LICENCE
[S003]: https://github.com/webmin/webmin.com/tree/35be3ede414bac92fb5419de2ec41629c290e722
[S004]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/exim/exim-lib.pl
[S005]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/exim/install_check.pl
[S006]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/module.info
[S007]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/module.info
[S008]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/module.info
[S009]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/apache-webserver.md
[S010]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nginx-webserver.md
[S011]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/bacula-backup-lib.pl
[S012]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ui-demo/module.info
[S013]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/module.info
[S014]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/module.info
[S015]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/module.info
[S016]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/module.info
[S017]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/exim/module.info
[S018]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/module.info
[S019]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htpasswd-file/module.info
[S020]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/module.info
[S021]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/module.info
[S022]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/module.info
[S023]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/module.info
[S024]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/openslp/module.info
[S025]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/module.info
[S026]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/module.info
[S027]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/procmail/module.info
[S028]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/module.info
[S029]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/module.info
[S030]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/module.info
[S031]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sarg/module.info
[S032]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/module.info
[S033]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/module.info
[S034]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/module.info
[S035]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/module.info
[S036]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webalizer/module.info
[S037]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/module.info
[S038]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/module.info
[S039]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/module.info
[S040]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htaccess-htpasswd/module.info
[S041]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/module.info
[S042]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shell/module.info
[S043]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/module.info
[S044]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tunnel/module.info
[S045]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/updown/module.info
[S046]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xterm/module.info
[S047]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/module.info
[S048]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/module.info
[S049]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/change-user/module.info
[S050]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/help/module.info
[S051]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/module.info
[S052]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/module.info
[S053]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/module.info
[S054]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmincron/module.info
[S055]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/module.info
[S056]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/module.info
[S057]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/module.info
[S058]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/module.info
[S059]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/module.info
[S060]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/module.info
[S061]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/module.info
[S062]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/module.info
[S063]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/module.info
[S064]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/apache-lib.pl
[S065]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/index.cgi
[S066]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/create_virt.cgi
[S067]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/save_vserv.cgi
[S068]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/delete_vservs.cgi
[S069]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/create_dir.cgi
[S070]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/save_dir.cgi
[S071]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/save_htaccess.cgi
[S072]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_alias.pl
[S073]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_mime.pl
[S074]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_autoindex.pl
[S075]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_auth.pl
[S076]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_authz_host.pl
[S077]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/save_authgroup.cgi
[S078]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/save_authuser.cgi
[S079]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/auth-lib.pl
[S080]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_ssl.pl
[S081]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_http2.pl
[S082]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_proxy.pl
[S083]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_proxy_balancer.pl
[S084]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_cache.pl
[S085]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_rewrite.pl
[S086]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_mpm_event.pl
[S087]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_cgi.pl
[S088]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_fcgid.pl
[S089]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_env.pl
[S090]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_log_config.pl
[S091]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_status.pl
[S092]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_info.pl
[S093]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/restart.cgi
[S094]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/start.cgi
[S095]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/stop.cgi
[S096]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/backup_config.pl
[S097]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_php7.pl
[S098]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/named.conf and zone files including chroot paths; named -v; named-checkzone/named-checkconf; rndc/ndc; DNSSEC tools; optional Webmin peer RPC.md
[S099]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/bind8-lib.pl
[S100]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/index.cgi
[S101]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/create_master.cgi
[S102]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/create_slave.cgi
[S103]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/create_forward.cgi
[S104]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/edit_stub.cgi
[S105]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/delete_zone.cgi
[S106]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/edit_record.cgi
[S107]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/delete_recs.cgi
[S108]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/save_soa.cgi
[S109]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/list_gen.cgi
[S110]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/bind8-lib.pl#L3145-L3157
[S111]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/create_view.cgi
[S112]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/edit_view.cgi
[S113]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/delete_view.cgi
[S114]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/create_delegation.cgi
[S115]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_acls.cgi
[S116]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_net.cgi
[S117]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_forwarding.cgi
[S118]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_logging.cgi
[S119]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_misc.cgi
[S120]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_dnssec.cgi
[S121]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_trusted.cgi
[S122]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/edit_zonekey.cgi
[S123]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/enable_zonedt.cgi
[S124]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_controls.cgi
[S125]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_rndc.cgi
[S126]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/conf_keys.cgi
[S127]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/edit_tls.cgi
[S128]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/check_zone.cgi
[S129]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/start.cgi
[S130]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/stop.cgi
[S131]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/restart_zone.cgi
[S132]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/freeze_zone.cgi
[S133]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/unfreeze_zone.cgi
[S134]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/list_slaves.cgi
[S135]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/find_free.cgi
[S136]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/whois.cgi
[S137]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bind8/backup_config.pl
[S138]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ISC dhcpd config/include and lease files; dhcpd version command; PID/service control.md
[S139]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/index.cgi
[S140]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/dhcpd-lib.pl
[S141]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/save_subnet.cgi
[S142]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/save_shared.cgi
[S143]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/save_pool.cgi
[S144]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/save_group.cgi
[S145]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/delete_subnets.cgi
[S146]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/save_host.cgi
[S147]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/delete_hosts.cgi
[S148]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/save_options.cgi
[S149]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/save_iface.cgi
[S150]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/save_zones.cgi
[S151]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/save_keys.cgi
[S152]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/list_leases.cgi
[S153]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/delete_leases.cgi
[S154]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/start.cgi
[S155]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/stop.cgi
[S156]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/restart.cgi
[S157]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dhcpd/backup_config.pl
[S158]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Dovecot configuration/includes; dovecot --version; PID/init service; network, authentication, mail and SSL forms.md
[S159]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/index.cgi
[S160]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/dovecot-lib.pl
[S161]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/save_net.cgi
[S162]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/save_login.cgi
[S163]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/save_mail.cgi
[S164]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/save_ssl.cgi
[S165]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/apply.cgi
[S166]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/bootup.cgi
[S167]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/start.cgi
[S168]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/stop.cgi
[S169]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/dovecot/backup_config.pl
[S170]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Per-user/global fetchmailrc; fetchmail --version; check/run daemon, PID and cron operations.md
[S171]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/index.cgi
[S172]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/fetchmail-lib.pl
[S173]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/save_poll.cgi
[S174]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/save_global.cgi
[S175]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/edit_user.cgi
[S176]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/check.cgi
[S177]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/start.cgi
[S178]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/stop.cgi
[S179]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/save_cron.cgi
[S180]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/fetchmail/backup_config.pl
[S181]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htpasswd-file/index.cgi
[S182]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htpasswd-file/save.cgi
[S183]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htpasswd-file/save_sync.cgi
[S184]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Kea DHCPv4/DHCPv6/D2/Control Agent JSON files and includes; memfile CSV leases; PID/systemd state; journalctl logs; daemon -t validator.md
[S185]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/index.cgi
[S186]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/kea-dhcp-lib.pl
[S187]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/edit_options.cgi
[S188]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/save_options.cgi
[S189]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/save_shared.cgi
[S190]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/save_subnet.cgi
[S191]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/delete_objects.cgi
[S192]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/edit_ddns.cgi
[S193]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/save_ddns.cgi
[S194]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/runtime.cgi
[S195]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/save_text.cgi
[S196]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/restart.cgi
[S197]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/start.cgi
[S198]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/stop.cgi
[S199]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/kea-dhcp/backup_config.pl
[S200]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/OpenLDAP slapd.conf/slapd.d and schema files; Net::LDAP operations and LDIF; slapd version; init/PID; certificate generation.md
[S201]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/index.cgi
[S202]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/ldap-server-lib.pl
[S203]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/edit_browser.cgi
[S204]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/add_browser.cgi
[S205]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/save_browser.cgi
[S206]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/delete_browser.cgi
[S207]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/rename_browser.cgi
[S208]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/save_ldif.cgi
[S209]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/save_slapd.cgi
[S210]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/gencert.cgi
[S211]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/save_schema.cgi
[S212]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/up_schema.cgi
[S213]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/acl_save.cgi
[S214]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/up_acl.cgi
[S215]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/delete_acls.cgi
[S216]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/start.cgi
[S217]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/stop.cgi
[S218]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/apply.cgi
[S219]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/bootup.cgi
[S220]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/ldap-server/backup_config.pl
[S221]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/mbox/Maildir readers, mail composition and attachment handlers; mailboxes ACL.md
[S222]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/list_mail.cgi
[S223]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/mail_search.cgi
[S224]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/view_mail.cgi
[S225]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/detach.cgi
[S226]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/detachall.cgi
[S227]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/reply_mail.cgi
[S228]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/send_mail.cgi
[S229]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/delete_mail.cgi
[S230]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mailboxes/delete_all.cgi
[S231]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/index.cgi
[S232]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/list_versions.cgi
[S233]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/list_worlds.cgi
[S234]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/save_conf.cgi
[S235]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/save_users.cgi
[S236]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/list_conns.cgi
[S237]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/list_playtime.cgi
[S238]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/view_logs.cgi
[S239]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/save_world.cgi
[S240]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/change_world.cgi
[S241]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/save_backup.cgi
[S242]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/start.cgi
[S243]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/stop.cgi
[S244]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/restart.cgi
[S245]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/atboot.cgi
[S246]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/command.cgi
[S247]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/download.cgi
[S248]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/add_version.cgi
[S249]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/minecraft/change_version.cgi
[S250]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/DBI with DBD::mysql/DBD::MariaDB or CLI fallback; SQL metadata; mysql -V versus SELECT version(); mysqldump/import; my.cnf and service control.md
[S251]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/mysql-lib.pl
[S252]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/index.cgi
[S253]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/list_dbs.cgi
[S254]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/newdb.cgi
[S255]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/edit_dbase.cgi
[S256]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/drop_dbase.cgi
[S257]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/create_table.cgi
[S258]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_field.cgi
[S259]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/delete_fields.cgi
[S260]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_index.cgi
[S261]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_view.cgi
[S262]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/view_table.cgi
[S263]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/search_form.cgi
[S264]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/csv.cgi
[S265]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/edit_table.cgi
[S266]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_db.cgi
[S267]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/view-lib.pl
[S268]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/exec.cgi
[S269]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/exec_file.cgi
[S270]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_user.cgi
[S271]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/delete_users.cgi
[S272]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_host.cgi
[S273]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_tpriv.cgi
[S274]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_cpriv.cgi
[S275]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/list_vars.cgi
[S276]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_vars.cgi
[S277]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/list_procs.cgi
[S278]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/kill_procs.cgi
[S279]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/edit_binlogs.cgi
[S280]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_binlogs.cgi
[S281]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/flush_binlogs.cgi
[S282]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/purge_binlogs.cgi
[S283]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/backup_db.cgi
[S284]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/backup_form.cgi
[S285]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/download.cgi
[S286]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/import.cgi
[S287]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_cnf.cgi
[S288]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/save_ssl.cgi
[S289]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/start.cgi
[S290]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/stop.cgi
[S291]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/restart.cgi
[S292]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/mysql/backup_config.pl
[S293]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nginx.conf and includes; nginx -v/-V/-t; PID/service commands and enable-link directory.md
[S294]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/nginx-lib.pl
[S295]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/index.cgi
[S296]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_server.cgi
[S297]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/delete_servers.cgi
[S298]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_location.cgi
[S299]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/edit_location.cgi
[S300]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_docs.cgi
[S301]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_sdocs.cgi
[S302]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_ldocs.cgi
[S303]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_mime.cgi
[S304]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_ssl.cgi
[S305]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_fcgi.cgi
[S306]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_lfcgi.cgi
[S307]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_sproxy.cgi
[S308]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_lproxy.cgi
[S309]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_saccess.cgi
[S310]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_laccess.cgi
[S311]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_user.cgi
[S312]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_sgzip.cgi
[S313]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_lgzip.cgi
[S314]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_sssi.cgi
[S315]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_lrewrite.cgi
[S316]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_misc.cgi
[S317]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_net.cgi
[S318]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_logs.cgi
[S319]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/save_slogs.cgi
[S320]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/restart.cgi
[S321]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/start.cgi
[S322]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/stop.cgi
[S323]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nginx/backup_config.pl
[S324]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/openslp/index.cgi
[S325]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/openslp/save_snda.cgi
[S326]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/openslp/save_dacfg.cgi
[S327]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/openslp/save_netcfg.cgi
[S328]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/openslp/save_log.cgi
[S329]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/openslp/start.cgi
[S330]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/openslp/stop.cgi
[S331]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/main.cf/master.cf and map files; postconf/postmap/postalias; postqueue and postcat; postsuper queue controls; postfix check/reload.md
[S332]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/index.cgi
[S333]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/postfix-lib.pl
[S334]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/general.cgi
[S335]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/local_delivery.cgi
[S336]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/address_rewriting.cgi
[S337]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/save_opts.cgi
[S338]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/save_alias.cgi
[S339]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/save_map.cgi
[S340]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/delete_mappings.cgi
[S341]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/delete_aliases.cgi
[S342]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/smtpd.cgi
[S343]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/sasl.cgi
[S344]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/edit_access.cgi
[S345]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/save_sasl.cgi
[S346]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/client.cgi
[S347]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/sni.cgi
[S348]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/dependent.cgi
[S349]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/resource.cgi
[S350]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/rate.cgi
[S351]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/header.cgi
[S352]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/body.cgi
[S353]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/master.cgi
[S354]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/save_master.cgi
[S355]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/mailq.cgi
[S356]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/mailq_search.cgi
[S357]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/view_mailq.cgi
[S358]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/detach_queue.cgi
[S359]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/delete_queues.cgi
[S360]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/flushq.cgi
[S361]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/reload.cgi
[S362]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/start.cgi
[S363]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/stop.cgi
[S364]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postfix/backup_config.pl
[S365]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/DBI DBD::Pg or psql fallback; SELECT version() or psql -V; pg_hba.conf; SQL roles/schema; pg_dump/pg_restore; pg_ctl/init.md
[S366]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/postgresql-lib.pl
[S367]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/index.cgi
[S368]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/newdb.cgi
[S369]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/drop_dbase.cgi
[S370]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/edit_dbase.cgi
[S371]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/create_table.cgi
[S372]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/save_field.cgi
[S373]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/delete_fields.cgi
[S374]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/save_index.cgi
[S375]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/save_view.cgi
[S376]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/save_seq.cgi
[S377]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/view_table.cgi
[S378]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/search_form.cgi
[S379]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/csv.cgi
[S380]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/edit_table.cgi
[S381]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/view-lib.pl
[S382]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/exec.cgi
[S383]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/exec_file.cgi
[S384]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/save_user.cgi
[S385]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/save_group.cgi
[S386]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/delete_users.cgi
[S387]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/delete_groups.cgi
[S388]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/save_grant.cgi
[S389]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/delete_grants.cgi
[S390]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/save_host.cgi
[S391]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/delete_hosts.cgi
[S392]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/up.cgi
[S393]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/down.cgi
[S394]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/backup.cgi
[S395]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/backup_form.cgi
[S396]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/restore.cgi
[S397]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/import.cgi
[S398]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/download.cgi
[S399]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/start.cgi
[S400]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/stop.cgi
[S401]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/save_manual.cgi
[S402]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/postgresql/backup_config.pl
[S403]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Global /etc/procmailrc recipes, environment assignments and includes.md
[S404]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/procmail/save_recipe.cgi
[S405]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/procmail/delete_recipes.cgi
[S406]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/procmail/up.cgi
[S407]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/procmail/down.cgi
[S408]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/procmail/save_env.cgi
[S409]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/procmail/save_inc.cgi
[S410]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/procmail/manual_save.cgi
[S411]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ProFTPD conf/includes and .ftpaccess; version -v; syntax test -t; PID/init and standalone versus inetd mode.md
[S412]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/index.cgi
[S413]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/proftpd-lib.pl
[S414]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/create_virt.cgi
[S415]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_virt.cgi
[S416]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_anon.cgi
[S417]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_dir.cgi
[S418]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_ftpaccess.cgi
[S419]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/create_dirlimit.cgi
[S420]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_ftpusers.cgi
[S421]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_limit.cgi
[S422]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_lserv.cgi
[S423]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_global.cgi
[S424]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_dserv.cgi
[S425]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/save_aserv.cgi
[S426]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/apply.cgi
[S427]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/start.cgi
[S428]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/stop.cgi
[S429]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/proftpd/backup_config.pl
[S430]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/index.cgi
[S431]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/save_opts.cgi
[S432]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/save_locals.cgi
[S433]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/save_rcpts.cgi
[S434]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/save_bads.cgi
[S435]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/save_alias.cgi
[S436]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/save_virt.cgi
[S437]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/save_route.cgi
[S438]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/save_percents.cgi
[S439]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/save_assign.cgi
[S440]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/delete_assigns.cgi
[S441]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/list_queue.cgi
[S442]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/view_queue.cgi
[S443]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/detach_queue.cgi
[S444]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/delete_queue.cgi
[S445]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/delete_queues.cgi
[S446]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/start.cgi
[S447]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/stop.cgi
[S448]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/qmailadmin/backup_config.pl
[S449]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/smb.conf and password/group synchronization; smbstatus/smbpasswd/pdbedit/net helpers; smbd/nmbd and winbind service controls.md
[S450]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/index.cgi
[S451]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/samba-lib.pl
[S452]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_fshare.cgi
[S453]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_copy.cgi
[S454]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/delete_share.cgi
[S455]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_smb.cgi
[S456]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_sec.cgi
[S457]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_fperm.cgi
[S458]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_fname.cgi
[S459]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_fmisc.cgi
[S460]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_pshare.cgi
[S461]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_popts.cgi
[S462]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_print.cgi
[S463]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_euser.cgi
[S464]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/delete_euser.cgi
[S465]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_group.cgi
[S466]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_sync.cgi
[S467]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_gsync.cgi
[S468]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_net.cgi
[S469]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_bind.cgi
[S470]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_pass.cgi
[S471]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_misc.cgi
[S472]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/view_users.cgi
[S473]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/kill_user.cgi
[S474]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/kill_users.cgi
[S475]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/save_winbind.cgi
[S476]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/start_wb.cgi
[S477]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/stop_wb.cgi
[S478]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/restart_wb.cgi
[S479]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/start.cgi
[S480]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/stop.cgi
[S481]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/restart.cgi
[S482]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/samba/backup_config.pl
[S483]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sarg/index.cgi
[S484]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sarg/save_log.cgi
[S485]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sarg/save_report.cgi
[S486]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sarg/save_style.cgi
[S487]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sarg/generate.cgi
[S488]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sarg/view.cgi
[S489]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sarg/save_sched.cgi
[S490]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/sendmail.cf/sendmail.mc M4 sources, aliases/access/virtuser/mailertable/generic maps, queue and sendmail commands.md
[S491]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/index.cgi
[S492]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_cws.cgi
[S493]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_masq.cgi
[S494]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_ports.cgi
[S495]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_opts.cgi
[S496]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_alias.cgi
[S497]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/edit_afile.cgi
[S498]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/edit_ffile.cgi
[S499]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/edit_rfile.cgi
[S500]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_relay.cgi
[S501]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_access.cgi
[S502]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_trusts.cgi
[S503]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_virtuser.cgi
[S504]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_generic.cgi
[S505]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_domain.cgi
[S506]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_mailer.cgi
[S507]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/save_feature.cgi
[S508]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/manual_features.cgi
[S509]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/build.cgi
[S510]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/list_mailq.cgi
[S511]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/view_mailq.cgi
[S512]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/qdetach.cgi
[S513]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/flushq.cgi
[S514]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/del_mailqs.cgi
[S515]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/move.cgi
[S516]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/start.cgi
[S517]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/stop.cgi
[S518]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sendmail/backup_config.pl
[S519]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/SpamAssassin local/user prefs and DB/LDAP backends; spamassassin -V, spamd/Amavis apply and Procmail integration.md
[S520]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/index.cgi
[S521]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/spam-lib.pl
[S522]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/save_white.cgi
[S523]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/save_score.cgi
[S524]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/save_header.cgi
[S525]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/save_report.cgi
[S526]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/save_user.cgi
[S527]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/save_priv.cgi
[S528]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/save_db.cgi
[S529]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/edit_awl.cgi
[S530]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/deleteone_awl.cgi
[S531]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/deleteall_awl.cgi
[S532]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/setup.cgi
[S533]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/save_procmail.cgi
[S534]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/save_amavisd.cgi
[S535]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/spam/apply.cgi
[S536]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/index.cgi
[S537]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/open.cgi
[S538]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/sqlite-lib.pl
[S539]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/database.cgi
[S540]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/table.cgi
[S541]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/save_row.cgi
[S542]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/delete_rows.cgi
[S543]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/create_table.cgi
[S544]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/rename_table.cgi
[S545]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/save_column.cgi
[S546]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/drop_column.cgi
[S547]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/drop_table.cgi
[S548]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sqlite/exec.cgi
[S549]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/squid.conf/includes, ACL/auth helper/password files, PID/service, cache manager, cache purge/init and log reports.md
[S550]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/index.cgi
[S551]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/squid-lib.pl
[S552]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_ports.cgi
[S553]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_cache_host.cgi
[S554]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_icp.cgi
[S555]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/acl_save.cgi
[S556]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/http_access_save.cgi
[S557]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/http_reply_access_save.cgi
[S558]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/icp_access_save.cgi
[S559]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/move_http.cgi
[S560]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_authparam.cgi
[S561]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_nuser.cgi
[S562]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_mem.cgi
[S563]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_cache.cgi
[S564]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_refresh.cgi
[S565]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/always_save.cgi
[S566]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/never_save.cgi
[S567]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_pool.cgi
[S568]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/pool_access_save.cgi
[S569]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/move_pool.cgi
[S570]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_logs.cgi
[S571]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_headeracc.cgi
[S572]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_admin.cgi
[S573]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/save_progs.cgi
[S574]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/cachemgr.cgi
[S575]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/purge.cgi
[S576]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/init_cache.cgi
[S577]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/clear.cgi
[S578]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/chown.cgi
[S579]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/start.cgi
[S580]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/stop.cgi
[S581]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/restart.cgi
[S582]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/squid/backup_config.pl
[S583]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/sshd_config/ssh_config and Match/Host scopes; sshd -h version parsing; authorized keys and ssh-keygen; socket-unit/PID/HUP lifecycle.md
[S584]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/index.cgi
[S585]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/sshd-lib.pl
[S586]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_users.cgi
[S587]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_access.cgi
[S588]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_misc.cgi
[S589]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_net.cgi
[S590]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_host.cgi
[S591]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/list_hosts.cgi
[S592]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/edit_keys.cgi
[S593]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/save_sync.cgi
[S594]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/apply.cgi
[S595]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/start.cgi
[S596]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/stop.cgi
[S597]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/sshd/backup_config.pl
[S598]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Global/per-log Webalizer configuration, generated report files, Webalizer command and cron.md
[S599]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webalizer/index.cgi
[S600]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webalizer/save_log.cgi
[S601]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webalizer/save_global.cgi
[S602]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webalizer/mass.cgi
[S603]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webalizer/view_log.cgi
[S604]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webalizer/webalizer-lib.pl
[S605]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webalizer/edit_log.cgi
[S606]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Installed Perl module metadata, CPAN download/build/install/uninstall workflows.md
[S607]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/index.cgi
[S608]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/edit_mod.cgi
[S609]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/download.cgi
[S610]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/install.cgi
[S611]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/cpan.cgi
[S612]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/uninstall.cgi
[S613]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/uninstall_mods.cgi
[S614]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/cpan/delete_file.cgi
[S615]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Stored shell command definitions, parameter forms, file editors and SQL commands; local/remote RPC execution.md
[S616]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/edit_cmd.cgi
[S617]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/save_cmd.cgi
[S618]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/run.cgi
[S619]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/edit_file.cgi
[S620]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/save_file.cgi
[S621]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/edit_sql.cgi
[S622]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/save_sql.cgi
[S623]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/custom/sql.cgi
[S624]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Filesystem reads and native/helper operations for copy/move/delete, ACLs, attributes, SELinux, archives and transfer.md
[S625]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/index.cgi
[S626]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/download.cgi
[S627]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/edit_file.cgi
[S628]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/search.cgi
[S629]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/create_file.cgi
[S630]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/create_folder.cgi
[S631]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/save_file.cgi
[S632]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/copy.cgi
[S633]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/cut.cgi
[S634]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/paste.cgi
[S635]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/rename.cgi
[S636]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/delete.cgi
[S637]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/chown.cgi
[S638]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/chmod.cgi
[S639]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/setfacl.cgi
[S640]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/chattr.cgi
[S641]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/chcon.cgi
[S642]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/compress.cgi
[S643]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/extract.cgi
[S644]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/upload.cgi
[S645]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/http_download.cgi
[S646]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/bookmark.cgi
[S647]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/filemin/save_config.cgi
[S648]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Selected .htaccess files, auth password/group files and useradmin/Apache helpers.md
[S649]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htaccess-htpasswd/save_dir.cgi
[S650]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htaccess-htpasswd/delete.cgi
[S651]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htaccess-htpasswd/save_user.cgi
[S652]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/htaccess-htpasswd/save_group.cgi
[S653]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/php.ini and PHP-FPM pool files, discovered PHP binaries/versions, extension config and package installation.md
[S654]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/index.cgi
[S655]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/list_ini.cgi
[S656]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/phpini-lib.pl
[S657]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/save_vars.cgi
[S658]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/save_dirs.cgi
[S659]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/save_db.cgi
[S660]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/save_limits.cgi
[S661]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/save_errors.cgi
[S662]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/save_session.cgi
[S663]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/save_disable.cgi
[S664]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/save_misc.cgi
[S665]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/edit_mods.cgi
[S666]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/install_mod.cgi
[S667]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/list_pkgs.cgi
[S668]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/delete_pkgs.cgi
[S669]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/phpini/save_manual.cgi
[S670]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Non-interactive shell execution and command history.md
[S671]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/shell/index.cgi
[S672]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/55 monitor handler files; protocol probes, native/CLI module checks, SQL queries, cron history and local/remote commands.md
[S673]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/edit_mon.cgi
[S674]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/save_mon.cgi
[S675]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/list_tmpls.cgi
[S676]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/save_tmpl.cgi
[S677]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/delete_mons.cgi
[S678]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/index.cgi
[S679]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/refresh.cgi
[S680]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/status-lib.pl
[S681]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/save_sched.cgi
[S682]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/edit_sched.cgi
[S683]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/monitor.pl
[S684]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/query-monitor.pl
[S685]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/exec-monitor.pl
[S686]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/alive-monitor.pl
[S687]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/apache-monitor.pl
[S688]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/bind8-monitor.pl
[S689]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/change-monitor.pl
[S690]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/consume-monitor.pl
[S691]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/dhcpd-monitor.pl
[S692]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/dns-monitor.pl
[S693]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/dovecot-monitor.pl
[S694]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/du-monitor.pl
[S695]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/fail2ban-monitor.pl
[S696]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/file-monitor.pl
[S697]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/firewalld-monitor.pl
[S698]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/ftp-monitor.pl
[S699]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/hostsentry-monitor.pl
[S700]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/http-monitor.pl
[S701]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/iface-monitor.pl
[S702]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/imap-monitor.pl
[S703]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/inetd-monitor.pl
[S704]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/init-monitor.pl
[S705]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/ldap-monitor.pl
[S706]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/load-monitor.pl
[S707]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/mailq-monitor.pl
[S708]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/mailserver-monitor.pl
[S709]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/memory-monitor.pl
[S710]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/mon-monitor.pl
[S711]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/mysql-monitor.pl
[S712]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/nfs-monitor.pl
[S713]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/oldfile-monitor.pl
[S714]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/phpini-monitor.pl
[S715]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/ping-monitor.pl
[S716]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/portsentry-monitor.pl
[S717]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/postfix-monitor.pl
[S718]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/postgresql-monitor.pl
[S719]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/proc-monitor.pl
[S720]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/proftpd-monitor.pl
[S721]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/qmailadmin-monitor.pl
[S722]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/raid-monitor.pl
[S723]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/reboot-monitor.pl
[S724]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/rssh-monitor.pl
[S725]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/samba-monitor.pl
[S726]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/sendmail-monitor.pl
[S727]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/sensors-monitor.pl
[S728]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/slapd-monitor.pl
[S729]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/smtp-monitor.pl
[S730]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/space-monitor.pl
[S731]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/squid-monitor.pl
[S732]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/sshd-monitor.pl
[S733]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/sslcert-monitor.pl
[S734]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/tcp-monitor.pl
[S735]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/traffic-monitor.pl
[S736]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/usermin-monitor.pl
[S737]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/webmin-monitor.pl
[S738]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/status/xinetd-monitor.pl
[S739]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/HTTP relay through Webmin with credentials, URL rewriting and cookies.md
[S740]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tunnel/index.cgi
[S741]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tunnel/link.cgi
[S742]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tunnel/login.cgi
[S743]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/tunnel/seturl.cgi
[S744]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/File upload/download and HTTP/FTP fetch, scheduled/background jobs and cancellation.md
[S745]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/updown/upload.cgi
[S746]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/updown/fetch.cgi
[S747]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/updown/cancel.cgi
[S748]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/updown/download.cgi
[S749]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/WebSocket PTY shell with sudo-only user mode.md
[S750]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/xterm/index.cgi
[S751]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Webmin users/groups, per-module ACLs, Unix auth/sync, SQL/LDAP userdb, certificates, sessions and TOTP/Authy.md
[S752]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/index.cgi
[S753]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/acl-lib.pl
[S754]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/save_user.cgi
[S755]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/delete_users.cgi
[S756]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/save_group.cgi
[S757]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/delete_groups.cgi
[S758]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/save_acl.cgi
[S759]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/acl_security.pl
[S760]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/edit_unix.cgi
[S761]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/save_unix.cgi
[S762]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/save_sync.cgi
[S763]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/convert.cgi
[S764]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/save_pass.cgi
[S765]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/forgot_send.cgi
[S766]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/edit_sql.cgi
[S767]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/save_sql.cgi
[S768]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/schema.cgi
[S769]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/twofactor_form.cgi
[S770]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/save_twofactor.cgi
[S771]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/test_twofactor.cgi
[S772]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/cert_form.cgi
[S773]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/cert_issue.cgi
[S774]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/cert_output.cgi
[S775]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/list_sessions.cgi
[S776]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/delete_session.cgi
[S777]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/acl/switch.cgi
[S778]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Module backup_config.pl hooks; tar.gz snapshots to local/SSH/FTP; schedules and restore hooks.md
[S779]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/index.cgi
[S780]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/backup-config-lib.pl
[S781]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/backup.cgi
[S782]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/save.cgi
[S783]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/edit.cgi
[S784]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/backup-config/restore.cgi
[S785]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/User language/theme preference and optional self-password change.md
[S786]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/change-user/change.cgi
[S787]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/change-user/index.cgi
[S788]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Registered Webmin peers/groups, stored credentials, LAN probes, HTTP tunnel and Perl RPC.md
[S789]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/save_serv.cgi
[S790]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/delete_servs.cgi
[S791]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/servers-lib.pl
[S792]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/find.cgi
[S793]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/save_auto.cgi
[S794]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/login.cgi
[S795]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/logout.cgi
[S796]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/servers/link.cgi
[S797]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Separate Usermin service configuration, users/module ACLs, sessions, SSL, install/upgrade and start/stop.md
[S798]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/edit_users.cgi
[S799]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/edit_acl.cgi
[S800]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/edit_defacl.cgi
[S801]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/usermin-lib.pl
[S802]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/edit_ssl.cgi
[S803]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/list_sessions.cgi
[S804]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/delete_session.cgi
[S805]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/copycert.cgi
[S806]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/start.cgi
[S807]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/stop.cgi
[S808]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/restart.cgi
[S809]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/bootup.cgi
[S810]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/install_mod.cgi
[S811]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/delete_mod.cgi
[S812]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/usermin/upgrade.cgi
[S813]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/miniserv configuration, access/session/auth limits, logging, TLS/certificates/ACME, module installation and own service.md
[S814]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/index.cgi
[S815]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/webmin-lib.pl
[S816]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_bind.cgi
[S817]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_access.cgi
[S818]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_session.cgi
[S819]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_lock.cgi
[S820]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/clear_blocked.cgi
[S821]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_twofactor.cgi
[S822]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/twofactor-funcs-lib.pl
[S823]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_ssl.cgi
[S824]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/edit_ssl.cgi
[S825]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/edit_ipkey.cgi
[S826]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/newkey.cgi
[S827]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/download_cert.cgi
[S828]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/letsencrypt-lib.pl
[S829]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/setup_ca.cgi
[S830]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_ca.cgi
[S831]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/edit_ca.cgi
[S832]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_log.cgi
[S833]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/edit_log.cgi
[S834]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/install_mod.cgi
[S835]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/delete_mod.cgi
[S836]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/clone_mod.cgi
[S837]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/edit_upgrade.cgi
[S838]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/bootup.cgi
[S839]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_proxy.cgi
[S840]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/edit_sendmail.cgi
[S841]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_referers.cgi
[S842]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmin/change_anon.cgi
[S843]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webmincron/webmincron-lib.pl
[S844]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/Action log search by actor/module/time/session; file diffs, commands/SQL, annotations/notification and file rollback.md
[S845]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/search.cgi
[S846]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/view.cgi
[S847]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/webminlog-lib.pl
[S848]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/rollback.cgi
[S849]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/webminlog/save_notify.cgi
[S850]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/index.cgi
[S851]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_director.cgi
[S852]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_fdirector.cgi
[S853]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/delete_fdirectors.cgi
[S854]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_client.cgi
[S855]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/delete_clients.cgi
[S856]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_storage.cgi
[S857]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_storagec.cgi
[S858]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_sdirector.cgi
[S859]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/delete_storages.cgi
[S860]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_device.cgi
[S861]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/delete_devices.cgi
[S862]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_fileset.cgi
[S863]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/delete_filesets.cgi
[S864]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_job.cgi
[S865]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/delete_jobs.cgi
[S866]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_schedule.cgi
[S867]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/delete_schedules.cgi
[S868]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_gjob.cgi
[S869]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_group.cgi
[S870]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_sync.cgi
[S871]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/save_pool.cgi
[S872]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/delete_pools.cgi
[S873]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/poolstatus_form.cgi
[S874]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/dirstatus_form.cgi
[S875]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/clientstatus_form.cgi
[S876]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/storagestatus_form.cgi
[S877]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/list.cgi
[S878]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/treechooser.cgi
[S879]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/restore_form.cgi
[S880]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/backup.cgi
[S881]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/cancel_jobs.cgi
[S882]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/restore.cgi
[S883]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/label.cgi
[S884]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/mount.cgi
[S885]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/delete_volumes.cgi
[S886]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/apply.cgi
[S887]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/start.cgi
[S888]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/stop.cgi
[S889]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/restart.cgi
[S890]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/bootup.cgi
[S891]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/backup_config.pl
[S892]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/netbsd-iscsi target package; /etc/iscsi/targets, /etc/iscsi/auths, PID/init; extent/device/target records.md
[S893]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/save_extent.cgi
[S894]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/delete_extents.cgi
[S895]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/iscsi-server-lib.pl
[S896]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/save_device.cgi
[S897]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/delete_devices.cgi
[S898]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/save_target.cgi
[S899]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/delete_targets.cgi
[S900]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/save_user.cgi
[S901]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/delete_users.cgi
[S902]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/save_opts.cgi
[S903]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/start.cgi
[S904]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/stop.cgi
[S905]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/restart.cgi
[S906]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/atboot.cgi
[S907]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-server/backup_config.pl
[S908]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/IET/iscsitarget ietd.conf, targets.allow/initiators.allow, ietadm presence and PID/init controls.md
[S909]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/save_target.cgi
[S910]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/delete_targets.cgi
[S911]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/iscsi-target-lib.pl
[S912]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/save_auth.cgi
[S913]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/save_allow.cgi
[S914]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/delete_allows.cgi
[S915]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/up_allow.cgi
[S916]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/down_allow.cgi
[S917]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/save_addr.cgi
[S918]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/save_conn.cgi
[S919]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/save_timeout.cgi
[S920]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/start.cgi
[S921]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/stop.cgi
[S922]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/restart.cgi
[S923]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-target/atboot.cgi
[S924]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/save_target.cgi
[S925]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/delete_targets.cgi
[S926]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/iscsi-tgtd-lib.pl
[S927]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/start.cgi
[S928]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/stop.cgi
[S929]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/restart.cgi
[S930]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/iscsi-tgtd/atboot.cgi
[S931]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/OS print backends; CUPS lpstat/lpadmin/cancel and printers/classes/config files; spool reads and test-page jobs.md
[S932]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/index.cgi
[S933]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/lpadmin-lib.pl
[S934]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/cups-lib.pl
[S935]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/save_printer.cgi
[S936]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/delete_printer.cgi
[S937]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/list_jobs.cgi
[S938]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/view_job.cgi
[S939]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/cancel_all.cgi
[S940]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/test_form.cgi
[S941]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/test_print.cgi
[S942]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/start.cgi
[S943]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/stop.cgi
[S944]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/restart.cgi
[S945]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/cluster.cgi
[S946]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/cluster_add.cgi
[S947]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/lpadmin/cluster_delete.cgi
[S948]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ypserv/ypbind/yppasswdd, source maps, /var/yp Makefile, securenets/ypserv.conf, nsswitch and ypinit/yppush helpers.md
[S949]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/index.cgi
[S950]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_client.cgi
[S951]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_server.cgi
[S952]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/nis-lib.pl
[S953]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_passwd_shadow.cgi
[S954]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/edit_passwd_shadow_full.cgi
[S955]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_group.cgi
[S956]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_netgroup.cgi
[S957]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_hosts.cgi
[S958]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_ethers.cgi
[S959]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_netmasks.cgi
[S960]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_networks.cgi
[S961]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_services.cgi
[S962]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_protocols.cgi
[S963]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_rpc.cgi
[S964]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_aliases.cgi
[S965]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_switch.cgi
[S966]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/edit_tables.cgi
[S967]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/build.cgi
[S968]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/save_security.cgi
[S969]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/nis/backup_config.pl
[S970]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/PoPToP pptpd.conf, PPP options/chap-secrets, process/interface/log session reconstruction and service control.md
[S971]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/save_conf.cgi
[S972]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/pptp-server-lib.pl
[S973]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/save_secret.cgi
[S974]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/delete_secrets.cgi
[S975]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/save_options.cgi
[S976]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/list_conns.cgi
[S977]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/disc.cgi
[S978]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/start.cgi
[S979]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/stop.cgi
[S980]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/apply.cgi
[S981]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/pptp-server/backup_config.pl
[S982]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/inetd/xinetd stunnel entries plus stunnel config parsing; version -V/-version; super-server apply.md
[S983]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/save_stunnel.cgi
[S984]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/delete_tunnels.cgi
[S985]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/stunnel-lib.pl
[S986]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/edit_stunnel.cgi
[S987]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/apply.cgi
[S988]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/stunnel/backup_config.pl
[S989]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/backup-configuration-files.md
[S990]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/apache/mod_perl.pl
[S991]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/iscsi-server.md
[S992]: https://www.bacula.org/15.0.x-manuals/en/main/New_Features_in_9_0_0.html#SECTION0080210000000000000000
[S993]: https://github.com/webmin/webmin/blob/42d340c8210d7db97d44f7d31b607758cead2552/bacula-backup/bacula-backup-lib.pl#L78-L110
[S994]: https://openprinting.github.io/cups/doc/cupspm.html
[S995]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/nis-client-and-server.md
[S996]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/pptp-vpn-server.md
[S997]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/ssl-tunnels.md
[S998]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/system-and-server-status.md
[S999]: https://httpd.apache.org/docs/2.4/programs/httpd.html
[S1000]: https://nginx.org/en/docs/control.html
[S1001]: https://www.postgresql.org/docs/current/libpq-cancel.html
[S1002]: https://www.sqlite.org/c3ref/set_authorizer.html
[S1003]: https://man.openbsd.org/sshd.8
[S1004]: https://github.com/webmin/webmin.com/blob/35be3ede414bac92fb5419de2ec41629c290e722/content/docs/Modules/webmin-users.md
