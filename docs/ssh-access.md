# SSH access to cluster nodes

`pkg/sshsection` and `pkg/sshaccess` are client packages for plugins that reach the nodes of one cluster over SSH. Like the other SSH client packages, they are not part of the broker protocol.

- `pkg/sshsection` defines the `ssh` section of a cluster in a plugin's cluster file: its types, its meaning and its strict parser. Every plugin that reads the same file uses this one definition. `testdata/valid.yaml` and `testdata/invalid.yaml` hold the examples that every reader must accept and refuse.
- `pkg/sshaccess` keeps the SSH connections of one cluster. It opens them, shares them, closes them, and handles host-key approval.
- `pkg/nodebroker` runs the broker on the nodes of one cluster, over the connections of `pkg/sshaccess`, when the section sets `broker.enabled`. See [Brokers on the nodes](#brokers-on-the-nodes).

## The section

- A cluster without an `ssh` section has no SSH. A key `ssh:` without a value is an error, not a missing section.
- `user` is required. There is no default account.
- The decode is strict wherever the section appears. An unknown key, a duplicate key, a YAML merge key, a value of the wrong type, or a value that `Validate` refuses fails the decode of the whole section. The error names the line of the offending key or value.
- `host_keys` names compare in lower case without a trailing dot.
  - A node is pinned by its node name. An `alias` node is pinned by its node name too, never by its alias or its address, and a pin under an alias name is refused.
  - A jump host is pinned by the host that a `jump` entry or ssh_config's ProxyJump names, without user and port.
  - An IP address, or a name that is not a node name, must be a jump host that some `nodes.*.jump` entry names. The exception is a section with an `alias` node, whose jump hosts come from ssh_config and cannot be checked.
  - A pin in node-name form that names no node cannot be told from a typo by the section alone. `State` and `Check` add a note naming it when the `Resolver` gives a complete list of nodes and no node uses `alias`. With an alias node, jump hosts can come from ssh_config, so no pin is named.
- A YAML alias (`ssh: *anchor`, or a node given as `*anchor`) is checked as strictly as the section it names.
- `broker.enabled` (default false) says whether a plugin may upload and run the broker on the cluster's nodes over these connections. `broker.command_lines` (default false) lets a plugin show people the command lines of the nodes' processes; agents never get them. The section has no other broker key; grants are the plugin's own fixed, read-only choice.
- A file that the section names (`ssh_config`, `identity_files`) must exist when a node is dialled. An identity file may be present only as its `.pub` file when the agent holds the private key, as OpenSSH allows. `identity_files` are offered before the other keys of the agent.

## Lifetime

`NewManager` connects to nothing. It returns an error when `Config.Resolver` is nil. `Config.Log` receives the manager's records: connects, failure classes, losses and approvals, with node names and classes but no accounts, addresses or paths. The calls are:

| Call | What it does |
|---|---|
| `Acquire(ctx, node)` | Returns a `Lease` on the node's connection. It dials the connection when there is none. |
| `Lease.Client()` | The shared client. Open channels on it; never close it. |
| `Lease.Ended()`, `Lease.Err()` | When and why the connection ended. `ErrClosed` means the manager closed; an `*Error` of `ClassConnectionLost` means the connection was lost. |
| `Lease.Release()` | Gives the lease back. It is safe to call more than once. |
| `State(ctx, node)` | What a person sees about the node: connection state, address, a host key waiting for approval. It never dials. |
| `Check(ctx, node)` | Dials once without taking a lease, to show the host key or the failure. |
| `Trust(ctx, node, fingerprint)` | Approves the shown key. |
| `Close()` | Ends every lease as stopped, closes every connection, and waits for them. |

- There is at most one connection per node. Callers that wait for the same node share one dial, and leases on it share one client.
- A dial runs while anyone waits for it. When the last waiter's context ends, the dial stops, and a later caller starts a new one. A stopped dial of a node does not count against the open-node limit when that node is asked for again.
- A connection closes when its last lease is released and it stays idle for `IdleTimeout`.
- At most `MaxSessionsPerNode` (9) leases share one connection: eight shells and a broker, which holds a lease of its own. OpenSSH's default of 10 sessions leaves one for the short sessions of a broker's start.
- At most `MaxOpenNodes` connections are open. Above the limit, the least recently used idle one closes.
- At most `MaxConcurrentDials` dials run at once.
- Only sshroute's keepalive rule ends a connection as lost. Received data and keepalive answers both count as life.
- Before a new lease takes a connection, the manager checks it for life:
  - Bytes received since the last look are life, so a busy connection is taken at once.
  - A connection quiet for `ProbeAfter` gets one keepalive. An answer, or any bytes that arrive within `ProbeTimeout`, is life.
  - A keepalive request that fails is no answer. The probe waits on: when the connection ends, the caller dials a new one; otherwise the full `ProbeTimeout` decides.
  - No life within `ProbeTimeout` gives only this caller a retryable `ClassNotAnswering` error. The connection and its leases stay until the keepalive rule decides.
- Two limits follow from these rules:
  - A link that still delivers data but can no longer send is alive by both rules, because received bytes count as life. New sessions on it hang until their own timeouts, and the connection ends only when nothing more arrives.
  - After a failed probe, the connection stays until the keepalive rule ends it, up to about a minute. Until then, each new lease probes again and fails with `ClassNotAnswering`, while the existing shells keep running.
- `Close` waits for dials and connections at most `CloseWait`. A dial that outlives it closes what it opened.
- `Close` records "stopped" before it closes the connections, so a lease never reads a stop as a lost connection.

## Addresses

A node's address comes from, in order:

1. its ssh_config `alias`;
2. `nodes.<node>.address` of the section;
3. the caller's `Resolver`;
4. the node name itself.

Only an `alias` node reads its own settings from ssh_config. A node without `alias` never looks itself up in ssh_config: its `Ciphers`, `KexAlgorithms`, `HostKeyAlgorithms` and the other settings there do not apply to it. They apply only to the jump hosts, which are always resolved in ssh_config, as `ssh -J` resolves them. The section's own keys, trust files and pins govern every hop.

The `Resolver` returns a `Directory`:

- `Nodes` maps node names to an `Address` with its source in words.
- A node can be listed without an address. Its name is then used, and `Address.Note` says why.
- `Complete` says the list holds every node. A name that a complete list lacks is refused with `ClassUnknownNode`, so a hostile node reference cannot make the manager dial a name of its choice.
- `Note` says why a list is not complete, for example a missing privilege.
- `Unlisted` is the message for a name that a complete list lacks. When it is empty, the message names the node.
- `Address.Check`, when set, decides about each address that this computer dials for the node: the addresses of `Host`, or of the node name when the node is listed without an address. It runs in the dialer, after name resolution and before each connection, so it sees the address that is really dialled, for every candidate address of a name. A refused address is never connected to, and the dial goes on with the next one. When the check refused addresses and no other address was dialled, the dial fails with `ClassAddressRefused`, which names the host, the addresses and why each was refused, and says when a connection to a refused address was opened and closed before the SSH handshake; no network failure is reported. It is retryable only when the addresses of this computer could not be read. When the check refused some addresses and the dialled ones failed, also at the time limit, the failure is `ClassNetwork` and its message names both. A caller whose hosts come from a source that it does not trust to name a node, such as the host of an API URL that can be a port forward or a tunnel, sets `sshroute.RefuseThisComputer`: it refuses loopback addresses, the unspecified address, the addresses of this computer's network interfaces and the IPv4 ranges of the addresses of its loopback interfaces (an AnyIP range on lo), also as IPv4-mapped IPv6; an IPv6 link-local address only on the interface its zone names, and a zone that names no interface in those words. After the connect and before the SSH handshake the check runs again on the address reached, and the route refuses a connection whose local and remote addresses are equal; both close the connection before any host key is offered, and end the dial without trying the next address of the name. That catches a local route to this computer, and narrows the window of an address added to an interface during the dial without closing it: an address that appears and disappears again within one dial can still be reached. A port forward or NAT of another address to this computer is not known to it. When this computer is itself a node, its address goes under `nodes.<node>.address`, which is not checked. Trust stays with the name: its `known_hosts` line must match, and a changed key of that name is refused.
- The check never runs for a node behind a jump host. The jump host resolves and dials the node, so the node's name needs no address on this computer, and this computer never sees the address. An address from the section or an ssh_config `alias` is the person's own and is not checked. A ProxyCommand would dial out of this computer's sight as well; ssh_config import refuses every ProxyCommand other than `none` (`ClassConfig`), so no command can bypass the check.
- `Directory` must return when its context ends, with the context's error; `Close` waits for it at most `CloseWait`. Any other failure should be an incomplete `Directory` with a `Note`. An error that is not the context's fails that call once, as `ClassUnknownFailure`, and is not retried.

## Trust

- Every hop of a route checks its own host key against the section's `known_hosts_files` and pins. This includes every jump host.
- A key that no file and no pin holds is refused. The failure carries a `HostKey` with the hop, the address, the algorithm, the fingerprint, and a command that prints the key on the host itself. The manager remembers that offer for `PendingKeyTTL`.
- `Trust` writes the key only when the fingerprint equals the latest offer for the node. It writes the key of that offer: the key of the hop that offered it, never a key that another hop or a later dial showed. `Trust` checks again that the known-hosts files did not change since the offer.
- A changed or revoked key is always refused, and `Trust` cannot approve it. A pinned host accepts only its pins and is never offered for approval.
- Trust belongs to the address and port, as in OpenSSH: an approved key is written for the host and port that offered it, not for the node name. Two nodes that a `Resolver` gives one address share that address's key. A caller whose nodes can share an address should pin them in `host_keys` or give each its own `address`.
- Nothing in these packages approves a key by itself. A caller must expose `Trust` only to a person who saw the fingerprint, never to an automated agent.

## Errors and texts

- Every failure is an `*Error` with a stable `Class`, a `Title`, a `Message`, a `Suggestion` and `Retryable`. `Error()` returns `Title: Message`.
- `ClassAddressRefused` is not retryable, since the same addresses give the same answer, unless the addresses of this computer could not be read. A caller with several nodes can try the next one.
- Messages name the file of a local problem by its base name, not by its directory. The exception is a permission fix, which names the full path because the `chmod` command needs it.
- Texts that belong to the calling plugin come from `Config.Texts`: the name of its cluster file, where a person compares a node's key, and where they approve it.
- An unreachable agent is recognised by `sshauth.ErrAgentUnavailable`.
- Two login failures are recognised by their text, and only for a hop whose host key was accepted, so a peer that showed no trusted key cannot choose them:
  - x/crypto's "unable to authenticate";
  - sshd's "too many authentication failures", matched without regard to case. For this one the message counts the agent's keys and suggests `identity_files` or `agent: false`.
- The log receives classes and node names only, never server text or secrets.

## Brokers on the nodes

With `ssh.broker.keep_broker: true` (default false; no effect and no error while `enabled` is false; Linux nodes only) the broker stays on a node in `$HOME/.systems-broker-kept-v1` between starts: one executable per SHA-256 and one small reference file per program and installation, nothing else. `Status.Kept` says what a node holds (`none`, `kept`, `foreign_version`, `unknown`) and what the last start did (reused, uploaded and kept, uploaded and not kept with the reason, option off); `CheckKept` asks the node and `RemoveKept` removes this installation's share (`RemoveOwn`) or the whole directory (`RemoveAll`), after stopping a broker of the program on that node. A plugin built before the key refuses the whole `ssh` section with the key's line: update every program that reads the file before you add it.

`pkg/nodebroker` keeps at most one broker per node of a cluster. A broker runs on a lease of the node's shared SSH connection. `New` starts nothing. The program gives, in `Config`:

- `SSH` and `Section`: the cluster's manager and its section. Without `broker.enabled`, every `Acquire` fails with `ClassOff` and `Status` says `off`; nothing connects.
- `Source`: the broker the program embeds (`NewSource`). Each program embeds its own copy, written by `scripts/embed-broker.sh` from the module version its `go.mod` pins. `Load` writes it below the user cache directory, in a directory that the program names. A build without it is `not_bundled`; a cache that cannot take it is `ClassCache`.
- `Grants`: the broker's only authority, `ProcessInventory` and `DriveTopology`, each off unless set. The broker gets no filesystem roots, no service or process control, no package authority, no enclosure queries. A copy of the broker stays on the node only with `broker.keep_broker: true`; see below.
- `MaxUploads` (default 1) and `UploadWriter`: how many broker uploads run at once in the cluster, and a hook that wraps the writer of an upload so that a scheduler can pace it. An upload gives back its place among the `MaxStarts` at its first byte, so a node that needs no upload does not wait behind one.
- `Owner` and `Cluster`: `OwnerID` names the program's sessions by cluster, node and account, so bootstrap's cleanup of stale sessions never touches another program's.
- `Texts`: the program's words for how to turn the broker on, how to get a build with it, and what a stopped connection means.

| Call | What it does |
|---|---|
| `Acquire(ctx, node)` | Returns a `Lease` on the node's broker. It starts the broker when none runs; callers that wait for the same node share one start. |
| `Lease.Client()`, `Lease.Memo()` | The shared client, and a store that ends with this broker run. Never close the client. |
| `Lease.Release()` | Gives the lease back. It is safe to call more than once. |
| `Status(node)` | `off`, `not_bundled`, `idle`, `starting`, `ready`, `failed` or `lost`, with the failure and when a view may start again. It starts nothing. |
| `Retry(node)` | Lets the next view start the broker at once after a failed start. Call it only when a person asked. |
| `Close()` | Stops every broker and start, and waits for them. Close it before the manager. |

- A broker closes when no lease used it for `IdleTimeout` (5 minutes), when its SSH connection ends, or with `Close`. A lost broker shows `lost` with its reason; the next `Acquire` starts a new one.
- At most `MaxOpen` (8) brokers run and `MaxStarts` (3) start at once. Above the limit, the least recently used idle broker closes; a broker in use never closes for another node.
- A start whose callers all left ends. A caller that comes while it winds down gets a start of its own.
- A failed start that may pass (the network, a busy node, a broker that did not come up, a discovery that failed in transport) is tried again only after 5 s, 15 s, 1 min, then every 5 min, however often views ask.
- A failure that would only repeat waits for `Retry`: a refused login or host key, a missing passphrase, a failed upload, a node that answered as another platform or lacks `sha256sum` and `shasum`, a cache that cannot take the broker, and every failure not known to pass.
- Failures are `*sshaccess.Error` values. They never show the node's own text (stderr); a failed deployment names its stage.
