# SSH access to cluster nodes

`pkg/sshsection` and `pkg/sshaccess` are client packages for plugins that reach the nodes of one cluster over SSH. Like the other SSH client packages, they are not part of the broker protocol.

- `pkg/sshsection` defines the `ssh` section of a cluster in a plugin's cluster file: its types, its meaning and its strict parser. Every plugin that reads the same file uses this one definition. `testdata/valid.yaml` and `testdata/invalid.yaml` hold the examples that every reader must accept and refuse.
- `pkg/sshaccess` keeps the SSH connections of one cluster. It opens them, shares them, closes them, and handles host-key approval.

## The section

- A cluster without an `ssh` section has no SSH. A key `ssh:` without a value is an error, not a missing section.
- `user` is required. There is no default account.
- The decode is strict wherever the section appears. An unknown key, a duplicate key, a YAML merge key, a value of the wrong type, or a value that `Validate` refuses fails the decode of the whole section. The error names the line of the offending key or value.
- `host_keys` names compare in lower case without a trailing dot. A name that is not a node name must be a jump host that some `nodes.*.jump` entry names (its host, without user and port). The one exception is a section with an `alias` node, whose jump hosts come from ssh_config and cannot be checked.
- A file that the section names (`ssh_config`, `identity_files`) must exist when a node is dialled. An identity file may be present only as its `.pub` file when the agent holds the private key, as OpenSSH allows. `identity_files` are offered before the other keys of the agent.

## Lifetime

`NewManager` connects to nothing. The calls are:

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
- At most `MaxSessionsPerNode` leases share one connection.
- At most `MaxOpenNodes` connections are open. Above the limit, the least recently used idle one closes.
- At most `MaxConcurrentDials` dials run at once.
- Keepalives find a connection that stopped answering. Before a new lease takes a connection that has been quiet for `ProbeAfter`, one keepalive is sent and waits up to `ProbeTimeout` for an answer. A connection that gives no answer ends as lost, and the caller gets a new connection.
- `Close` records "stopped" before it closes the connections, so a lease never reads a stop as a lost connection.

## Addresses

A node's address comes from, in order:

1. its ssh_config `alias`;
2. `nodes.<node>.address` of the section;
3. the caller's `Resolver`;
4. the node name itself.

The `Resolver` returns a `Directory`:

- `Nodes` maps node names to an `Address` with its source in words.
- A node can be listed without an address. Its name is then used, and `Address.Note` says why.
- `Complete` says the list holds every node. A name that a complete list lacks is refused with `ClassUnknownNode`, so a hostile node reference cannot make the manager dial a name of its choice.
- `Note` says why a list is not complete, for example a missing privilege.

## Trust

- Every hop of a route checks its own host key against the section's `known_hosts_files` and pins. This includes every jump host.
- A key that no file and no pin holds is refused. The failure carries a `HostKey` with the hop, the address, the algorithm, the fingerprint, and a command that prints the key on the host itself. The manager remembers that offer for `PendingKeyTTL`.
- `Trust` writes the key only when the fingerprint equals the latest offer for the node. It writes the key of that offer: the key of the hop that offered it, never a key that another hop or a later dial showed. `Trust` checks again that the known-hosts files did not change since the offer.
- A changed or revoked key is always refused, and `Trust` cannot approve it. A pinned host accepts only its pins and is never offered for approval.
- Nothing in these packages approves a key by itself. A caller must expose `Trust` only to a person who saw the fingerprint, never to an automated agent.

## Errors and texts

- Every failure is an `*Error` with a stable `Class`, a `Title`, a `Message`, a `Suggestion` and `Retryable`. `Error()` returns `Title: Message`.
- Messages name the file of a local problem by its base name, not by its directory. The exception is a permission fix, which names the full path because the `chmod` command needs it.
- Texts that belong to the calling plugin come from `Config.Texts`: the name of its cluster file, where a person compares a node's key, and where they approve it.
- Some failures are recognised by their text, because the shared packages and `x/crypto` report them only as text:
  - `sshauth`'s unreachable agent;
  - sshd's "too many authentication failures", matched without regard to case. For this one the message counts the agent's keys and suggests `identity_files` or `agent: false`.
- The log receives classes and node names only, never server text or secrets.
