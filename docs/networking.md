# Linux networking

`internal/platform/linuxnetwork.New()` returns four compiled-in `extension.Probe` implementations: `network.interfaces`, `network.routes`, `network.neighbors`, and `network.sockets`. Each returns fresh, immutable typed snapshot records. The runtime supplies pagination and sampled watch differencing; these probes do not implement an independent event stream or history store.

Linux is the implementation platform. Constructors remain available on other operating systems, but their capabilities report `UNSUPPORTED_OS` and collection returns `UNSUPPORTED`. They do not substitute command output, synthetic data, or another operating system's API.

## Native sources

Interfaces, addresses, routes, and IP neighbors come from bounded `NETLINK_ROUTE` multipart dumps. Interface counters include loopback and use `IFLA_STATS64` or the kernel's legacy 32-bit `IFLA_STATS`. Linux sets `counters_available` per row: measured zero is available, while missing statistics mark the snapshot partial. An address-only gap need not invalidate a complete enumeration of links and their counters. The interface `up` field reflects administrative `IFF_UP`, not carrier state. Addresses preserve the assigned host address and prefix length; point-to-point interfaces prefer `IFA_LOCAL`. IPv4 and IPv6 addresses are collected separately.

Routes include destination, gateway, output interface, table, priority, family, and namespace. Multipath routes produce one record per native next hop. `RTA_VIA` supports cross-family gateways. Routes using `RTA_NH_ID` are joined with native `RTM_GETNEXTHOP` objects, including multipath and resilient groups. A missing or inaccessible object marks gateway/interface coverage partial rather than supplying a guessed value. The wire schema does not expose route protocol, source-policy selectors, route type, encapsulation, multipath weight, socket-bound interface, interface address flags, or neighbor router flags. Native route selectors and next-hop identifiers participate in route identity even where the schema cannot display them.

Sockets come from `NETLINK_SOCK_DIAG`, using `inet_diag_req_v2` for TCP and UDP over IPv4 and IPv6. Records include endpoints, kernel state, inode, namespace, and kernel lifetime cookie. No socket byte counters are synthesized. Unknown native socket states remain visible as `STATE_<number>`. UDP state 7 is represented as `UNCONN`. Neighbor states preserve combined known flags and unknown bits.

The collector pins its Go thread while identifying the thread's network namespace and opening native sockets. It never calls `setns`, creates a namespace, requests elevation, or opens an arbitrary namespace path supplied by a request. Only the broker thread's current namespace is visible. A different namespace filter returns `UNSUPPORTED`, not an apparently empty successful snapshot.

## Socket identity and ownership

A socket record ID contains machine identity, boot identity, the network namespace identity, and the kernel cookie. Reusing an endpoint or inode does not reuse a socket identity. A kernel reply with `INET_DIAG_NOCOOKIE` is omitted and marks the batch partial; there is no endpoint-only fallback.

Ownership uses kernel `socket:[inode]` descriptor links under visible procfs process and task directories. Every visible same-network-namespace task is scanned, including tasks with private descriptor tables. Multiple descriptors held by one process produce one owner reference. Shared or inherited descriptors held by multiple processes produce all observed stable owner references, not an arbitrary single owner. A task match is attributed to its containing process identity, even when that process's leader has a different network namespace.

Each owner reference uses the trimmed machine ID (`/etc/machine-id`, then `/var/lib/dbus/machine-id`), boot ID, exact PID namespace link, PID, and `/proc/<pid>/stat` field 22 start token. The start token remains in native clock ticks. Process and task identities and task network namespaces are checked before and after descriptor enumeration. Unstable identities are discarded. Missing machine or boot identity prevents emitting incomplete owner references and marks ownership unknown.

After the descriptor scan, a second diagnostic sweep confirms the original cookie and inode before owners are attached. This prevents correlating a reused inode with a different socket lifetime. A vanished socket can remain in the sampled snapshot with unknown ownership; a subsequent runtime sample can remove it. Sockets without a procfs inode, such as some time-wait sockets, also retain unknown ownership.

`ownership_complete` means the bounded scan completed for stable tasks visible through the mounted procfs in the selected namespace without observed permission, identity, or scan-limit gaps. It does not mean every kernel reference has a process owner. Empty owners with complete visible coverage mean that no matching visible process reference was found. Empty owners with incomplete coverage mean unknown ownership. Hidden tasks, other network namespaces, and kernel-only references are not resolved. Permission failures, task churn, resource bounds, and failed lifetime revalidation mark partial visibility; known stable owners are retained where safe.

Procfs and netlink dumps are not an atomic transaction. Owner references describe observed descriptor links during the collection interval, not a globally synchronized instant.

## Filters

Socket filters combine by conjunction. PID matches any known stable owner. Port matches either endpoint. Protocol accepts `tcp`, `udp`, `tcp4`, `tcp6`, `udp4`, and `udp6`, case-insensitively. Address accepts a literal IP address or CIDR and matches either endpoint. IPv4-mapped literals and sufficiently specific mapped prefixes normalize to IPv4. State accepts the reported TCP state names or `UNCONN`, case-insensitively; hyphens normalize to underscores. Namespace must identify the current network namespace exactly, such as `net:[4026531992]`.

Interface address filters match assigned addresses, not every possible host in an interface's subnet. Route address filters match a gateway or a destination containing the requested address; CIDR filters match overlapping destinations. Neighbor address and state filters match the native neighbor entry. Neighbor state filtering can select one member of a combined state. PID, port, and transport protocol filters on non-socket probes, and state filters on interface or route probes, return `INVALID_ARGUMENT` rather than being ignored.

Compiled filters are shared by pointer across collection stages. Socket field filtering runs before ownership correlation without changing the PID predicate; PID selection runs only after stable process references and cookie/inode revalidation are available. Neighbor state matching checks whole native state members without building per-record delimiter strings.

The wire schema uses zero for an omitted PID or port filter, so an explicit port-zero query is not expressible. Scoped IPv6 address strings are rejected; namespace selection is explicit, and returned interface indices disambiguate interface-local data. Numeric PID filtering cannot fabricate an owner when ownership visibility is incomplete. Such results retain partial metadata.

## Bounds, cancellation, and errors

Collection has a five-second native work ceiling, shortened by the request timeout or caller deadline. Native netlink descriptors are nonblocking and polled against the context deadline with at most 50 milliseconds between cancellation checks. Procfs loops check context between bounded directory pages and individual operations. Individual procfs syscalls cannot be preempted by a Go context; no unbounded helper goroutines are started to disguise that limitation. File descriptors close when collection ends. Failed directory reads or descriptor cleanup mark visibility partial without discarding stable ownership matches already observed.

A snapshot stores at most 65,536 network records. Each native sweep processes at most 65,536 data messages; interface address dumps share the interface sweep budget, and external nexthop dumps share the route sweep budget. Nexthop expansion caps traversal at 65,536 steps and 16 levels per distinct referenced group. Socket lifetime confirmation receives a separate 65,536-message budget. Both socket sweeps together share a 64 MiB native-byte ceiling. Receive datagrams are bounded to 256 KiB. Ownership scans cap visible processes and tasks at 65,536 each, descriptor entries at 262,144 across tasks, and owner references at 262,144.

Shared task descriptor tables may be scanned more than once because assuming that all threads share their files would lose private tables. Directory pages contain at most 128 entries; process stat files are bounded to 16 KiB and identity files to 256 bytes. Limitation messages are bounded and deduplicated.

Bounds, truncated datagrams, kernel dump interruption, and netlink overrun are explicit limitations, never silent truncation. If useful native dumps succeeded, records already collected are returned with partial metadata and classified limitation text. If all dumps failed, collection returns a classified error. Cancellation and deadlines stop collection and return `CANCELLED` or `DEADLINE_EXCEEDED`. Native permission denial maps to `PERMISSION_DENIED`; missing diagnostic facilities map to `UNSUPPORTED`; exhausted memory, descriptor, or scan budgets map to `RESOURCE_EXHAUSTED`; interrupted or lost native dumps map to `DATA_GAP`; malformed kernel messages map to `INTERNAL`.

Capability checks perform a bounded real collection. They report actual availability, permission denial, missing kernel facilities, resource limits, or degraded visibility rather than inferring support merely from the operating system name.

## Sampling and validation

Watch updates are snapshot differences, not complete kernel connection-event capture. A connection that starts and ends between samples may never be observed. Samples cannot establish connection attempts, failures, or historical activity before the broker collected it. Runtime history covers only events actually observed during the broker session.

Deterministic tests cover native message lengths and alignment, address families and byte order, 64-bit and legacy counters, route next hops, neighbor state flags, socket cookies, shared ownership, thread-private tables, namespace boundaries, identity parsing, scan limits, cancellation, inode reuse, and filters. Fuzz targets cover native payloads, Linux netlink envelopes, procfs identity inputs, and request filters. Benchmarks cover decoder allocations, cookie-only revalidation, filtering, process start-token parsing, and bounded descriptor scans.

Run `GOWORK=off go test ./internal/platform/linuxnetwork` on Linux for native socket and routing conformance, including real loopback TCP and UDP sockets and stable self-ownership. IPv6 native cases explicitly report a skip when the host cannot bind IPv6 loopback. A non-Linux run exercises deterministic decoding and the unsupported-platform contract; it is not Linux runtime proof. Run `GOWORK=off go test ./internal/platform/linuxnetwork -run '^$' -bench . -benchmem` for measured performance. No benchmark numbers or Linux runtime-validation claim is established merely by compiling this package.
