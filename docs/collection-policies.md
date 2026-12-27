# Collection policies

A collection policy is a YAML file that tells Systems Broker how to read a
local product interface, such as a Ceph admin socket or a Proxmox status file,
and how to turn the responses into typed records. You write no Go code. The
engine performs every read, sends only commands from its own read-only
catalog, and checks every value against the record types you declare.

You can write and test a policy without a broker, with `brokerctl policy
validate`, `test` and `schema`. A client loads it into a running broker for the
time of its session. The broker accepts it only when the person who started the
broker granted its sources; see [Loading policies into a
broker](#loading-policies-into-a-broker).

## A complete small example

This policy lists Proxmox VE guests from `/etc/pve/.vmlist`, a JSON file that
pmxcfs serves on every cluster node.

```yaml
# guests.yaml
apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata:
  name: pve-guests
  version: 1.0.0
spec:
  platforms: [linux]
  interval: {default: 10s}
  sources:
    - name: vmlist
      kind: file
      instances: [{glob: /etc/pve/.vmlist}]
      owners: [root]
      data_class: [read]
  requests:
    - {name: vmlist, source: vmlist}
  records:
    - type: Guest
      foreach: {request: vmlist, path: '.ids.{vmid}'}
      identity: [vmid]
      fields:
        - {name: vmid, id: 1, type: uint64, from: {bind: vmid}}
        - {name: type, id: 2, type: enum, values: [qemu, lxc], from: {path: .type}}
        - {name: node, id: 3, type: string, max_length: 64, from: {path: .node}}
```

`foreach` walks `.ids` and binds each key to `vmid`, so each guest becomes one
record. Each field names a stable protobuf number (`id`), a type, and where its
value comes from.

A fixture replays saved responses. Create `fixtures/instances.yaml`:

```yaml
instances:
  - {source: vmlist, path: /etc/pve/.vmlist, dir: vmlist}
```

and save the file's content as `fixtures/vmlist/vmlist.json`:

```json
{"version": 42, "ids": {"100": {"node": "pve1", "type": "qemu", "version": 5}}}
```

Then check and run it:

```sh
brokerctl policy validate guests.yaml
brokerctl policy test guests.yaml --fixtures fixtures
```

`test` prints the records exactly as the broker will encode them:

```json
{"type": "Guest", "id": "100", "fields": {"vmid": "100", "type": "TYPE_QEMU", "node": "pve1"}}
```

Save the output with `--golden golden.json --update`, then run with
`--golden golden.json` in CI. The command fails when the output changes.

Two complete policies with fixtures live in
[`examples/policies`](../examples/policies): `ceph-osd` reads OSD admin
sockets, and `pve-cluster` reads cluster members and guests from pmxcfs.

## Error messages

Every problem names the file, line, column and JSON Pointer, then the fix:

```text
guests.yaml:12:13: /spec/sources/0/kind: "qmp" is not accepted; use one of: ceph_admin_socket, file
guests.yaml:15:7: /spec/sources/0/data_clas: unknown key "data_clas"; did you mean "data_class"?
guests.yaml:24:77: /spec/records/0/fields/1/from/path: ".{x}" selects many nodes; field paths may use only .key, .["key"] and [member=value]
```

`brokerctl policy validate --format json FILE...` prints the same problems with
a `code`, for editors and CI. Error messages never contain response data.

## YAML rules

- Keys are the schema's snake_case names; `apiVersion` is the one exception.
- Enum values are lower case with underscores: `ceph_admin_socket`,
  `read_sensitive`, `decimal_seconds_to_ns`.
- Durations are strings such as `250ms`, `15s` or `2m`.
- Keys ending in `bytes` take a number or `KiB`/`MiB`: `4096`, `512KiB`, `4MiB`.
- Text that YAML reads as a number or boolean needs quotes: `version: "1.0"`.
- Unknown keys, anchors, aliases, merge keys (`<<`), explicit tags, duplicate
  keys, null values and several documents in one file are rejected.
- JSON is accepted, because it is a subset of YAML.
- A file holds at most 1 MiB, 100,000 YAML nodes and 32 levels of nesting.

`brokerctl policy schema` prints a JSON Schema of this form for editor
completion. The validator remains the authority.

## Reference

### Document

| Key | Meaning |
| --- | --- |
| `apiVersion` | Must be `broker.omniview.dev/v1alpha1`. |
| `kind` | Must be `CollectionPolicy`. |
| `metadata.name` | `^[a-z][a-z0-9-]{0,62}$`. Probes become `policy.<name>.<record>`. |
| `metadata.version` | Semantic version, such as `1.2.0`. The major selects the record package `policy.<name>.v<major>`. |
| `metadata.description` | At most 512 bytes. |
| `spec.platforms` | Where the policy may load: `linux`, `darwin`, `windows`. Each source kind must support each listed platform. |
| `spec.collector` | `rules` (the default). `{wasm: {...}}` is reserved for the WebAssembly tier and is rejected by this engine with an `unsupported` diagnostic. |
| `spec.interval` | `default` (required) and `min`. `min` defaults to the engine floor of the sources: 5 s for admin sockets, 1 s for files. |
| `spec.limits` | `max_records` (at most 65,536) and `max_bytes` (at most 8 MiB) per collection. |

### Sources

A source is one kind of local endpoint. Each source lists path globs; every
matching path is one instance, and records are produced per instance.

| Key | Meaning |
| --- | --- |
| `name` | `^[a-z][a-z0-9_]{0,31}$`. |
| `kind` | `ceph_admin_socket` (Linux) or `file` (Linux). |
| `instances` | 1 to 8 `{glob: /absolute/path}` entries. |
| `max_instances` | Instances read per collection; default 128, at most 512. Extra instances are skipped and reported. |
| `owners` | 1 to 8 accepted owners: a user name such as `ceph`, or `"uid:167"`. |
| `timeouts` | `connect` (default 250 ms, at most 1 s), `request` (default 2 s, at most 5 s) and `hold` (default `request`, at most 5 s). File sources accept only `request`. |
| `max_response_bytes` | Default 1 MiB; at most 8 MiB for admin sockets and 1 MiB for files. |
| `concurrency` | Parallel instances; default 1, at most 8. One instance is always read serially. |
| `data_class` | Classes the requests need: `read`, `read_sensitive`, `read_expensive`. A file source has exactly one. |

**Globs.** A glob is an absolute path. A segment may contain placeholders
`{label:type}`: `uint` (a decimal number), `uuid` (lower-case UUID) or `name`
(`[A-Za-z0-9_][A-Za-z0-9_.-]*`). Placeholders never match `/`, `.` or `..`;
two placeholders need literal text between them. Labels become instance labels
for `from: {label: ...}`.

```yaml
instances:
  - glob: /var/run/ceph/{cluster:name}-osd.{osd:uint}.asok      # classic and pveceph
  - glob: /var/run/ceph/{fsid:uuid}/ceph-osd.{osd:uint}.asok     # cephadm
```

**Refused paths.** The engine never reads below `/proc`, `/sys`, `/dev`,
`/etc/pve/priv`, `/etc/ssh`, `/etc/shadow`, `/etc/gshadow`, `/etc/sudoers`,
`/root`, `/home`, `/run/credentials`, `/run/user`, `/run/containers` or
`/etc/containers/auth.json` or `/var/lib/kubelet/config.json`, in any spelling (`/var/run`, `/private`, case),
nor inside a hidden directory, nor files named `auth.json` or whose name
contains `.key` or ends in `keyring`. A glob with a placeholder directly in a directory that contains a
refused root, such as `/{x:name}/...`, is refused too. Kernel interfaces belong
to the broker's native probes.

### Requests

A request names one catalog command for socket sources, or reads the whole
file for file sources.

```yaml
requests:
  - {name: perf, source: osd, command: perf dump}
  - {name: counters, source: osd, command: perf dump, args: {logger: osd}}
  - {name: schema, source: osd, command: perf schema, refresh: per_instance_lifetime}
  - {name: ops, source: osd, command: dump_historic_ops, refresh: {every: 30s}}
```

`refresh` is `every_poll` (default), `per_instance_lifetime`, or
`{every: DURATION}`. Every request must be used by a record.

**Ceph admin socket catalog.** These are the only commands the engine sends.
The engine writes `{"prefix": COMMAND, "format": "json", ...args}` followed by
a NUL byte; no request byte comes from the policy. Each entry was checked
against Ceph v21.2.2 and v19.2.3; the catalog in `pkg/policy/catalog.go` cites
the registration and handler lines, and
`POLICY_VERIFY_UPSTREAM=1 go test ./pkg/policy -run Upstream` compares the
citations with upstream.

| Command | Class | Arguments | Daemons | Response cap |
| --- | --- | --- | --- | --- |
| `version` | `read` | none | all | 64 KiB |
| `status` | `read` | none | OSD | 64 KiB |
| `perf dump` | `read` | `logger`, `counter` (`^[A-Za-z0-9_.:+-]{1,128}$`) | all | 8 MiB |
| `perf schema` | `read` | none | all | 8 MiB |
| `dump_historic_ops` | `read_sensitive` | none | OSD | 8 MiB |
| `config diff` | `read_sensitive` | none | all | 1 MiB |

Not in the catalog, because they change state, act or write files:
`injectargs`, `config set`/`unset`, `perf reset`, `log flush`/`dump`/`reopen`,
`bench`, `compact`, `heap`, `flush_journal`, scrubbing and the generic
`output-file` argument. `config diff` responses lose every option named `key`,
`*_key`, `*_keys`, `*_url`, `*_urls`, `*_uri`, `*_uris`, or containing
`secret`, `password`, `passwd`, `token` or `credential`, whatever the grant.
No transform can see a masked member: `hash` accepts only scalars, so it never
hashes an object that contains one.

What the catalog gives per daemon: `version`, `perf dump`, `perf schema` and
`config diff` work on every daemon, monitors included; `status` and
`dump_historic_ops` are OSD commands. A monitor's `perf dump` keeps the
`{"mon": …}` group nesting; a monitor has no fsid in these commands, so take
it from the socket path. A daemon that does not know a command answers
`ERROR: …`, which becomes an `unavailable` limitation. `status` takes the
OSD's `osd_lock`, and `dump_historic_ops` drops history entries older than
their age limit, as the OSD does on its own. Ceph v18 prints `oldest_map` and
`newest_map` in `status`; the citations cover v19 and v21.

A placeholder may have a different shape in each glob, as long as its name is
the same. Both socket name forms of one cluster feed one identity this way:

```yaml
instances:
  - {glob: '/var/run/ceph/{cluster:name}-mon.{mon:name}.asok'}
  - {glob: '/var/run/ceph/{cluster:uuid}/ceph-mon.{mon:name}.asok'}
```

### Records

```yaml
records:
  - type: OsdCounter
    description: Integer performance counters.
    foreach: {request: perf, path: '.{group}.{counter}', when: {is: integer}}
    identity: [fsid, osd, group, counter]
    reserved: [8]
    fields:
      - {name: group, id: 3, type: string, max_length: 128, from: {bind: group}}
    display: {title: counter, plural: OSD counters, group_by: [osd, group]}
```

| Key | Meaning |
| --- | --- |
| `type` | UpperCamelCase, the name of the record message. |
| `foreach` | `request`, `path` with at most three bindings, and an optional `when`. Each selected node produces one record. |
| `when.is` | `object`, `array`, `string`, `number`, `integer` (no fraction or exponent), `fraction`, `bool` or `null`. |
| `when.exists` | A relative path that must select a node. |
| `identity` | Fields that identify a record. They are required; only `string`, `enum`, `uint64`, `int64` and `timestamp`, never `sensitive`. |
| `fields` | 1 to 64 fields. |
| `reserved` | Retired field IDs that may not be used again. |
| `display` | `title`, `plural` and `group_by` hints for consoles. |

### Fields

| Key | Meaning |
| --- | --- |
| `name` | snake_case, at most 63 bytes. |
| `id` | Protobuf field number: 1 to 536,870,911, outside 19,000 to 19,999. Never change or reuse it. |
| `type` | `uint64`, `int64`, `double`, `bool`, `string`, `enum`, `timestamp` (Unix ns), `duration` (ns) or `process_ref`. |
| `max_length` | Required for strings: 1 to 4096 bytes. A longer value is invalid, never truncated. |
| `values` | Enum values, `^[a-z0-9][a-z0-9_.-]{0,62}$`. Append only: a value's number is its position plus one. |
| `kind` | `counter`, `gauge`, `state` or `label`. |
| `unit` | `count`, `bytes`, `bytes_per_second`, `ns`, `seconds`, `percent`, `ratio` or `unix_ns`. |
| `required` | Drop the record when the value is absent or invalid. Otherwise the field stays absent; an absent value never reads as zero. |
| `sensitive` | Omit the field unless the grant includes `read_sensitive`. |
| `from` | Where the value comes from; see below. |
| `display` | `label`, `column` and `hidden`. |

**Selectors (`from`).** Exactly one of:

| Selector | Value |
| --- | --- |
| `{path: P}` | Path `P` relative to the `foreach` node. |
| `{request: R, path: P}` | Absolute path `P` in response `R`. `R` reads the same instance, or a source with one literal path. |
| `{bind: B}` | The key or index bound to `B` in the `foreach` path. |
| `{label: L}` | Instance label `L`; every glob of the source must define it. |
| `{join: {request, index, key, path}}` | Looks the record up in another response. `index` is a path with bindings, such as `.{group}.{counter}`; `key` gives one value per binding, a binding name or a relative path such as `.node`; `path` is relative to the joined entry. The index is built once per response. |
| `{builtin: instance_peer_process}` | The process behind a socket, as `broker.v1.ProcessRef`. Only for `process_ref` fields of socket sources. |

**Transforms.** Without `transform`, the field type's natural conversion
applies. Conversions are exact; numbers never pass through floating point.

| Transform | Input | Field types |
| --- | --- | --- |
| `uint64` | Integer, or a string of decimal digits (Ceph quotes some counters) | `uint64` |
| `int64` | Integer or signed digit string | `int64`, `timestamp`, `duration` |
| `double` | Number or numeric string | `double` |
| `bool` | `true`, `false`, `0` or `1` | `bool` |
| `string` | String, or the text of a number or boolean | `string` |
| `decimal_seconds_to_ns` | Decimal seconds such as Ceph's `12.000000123`, `1.5e-05` or Unix seconds `1766844000`, truncated to ns | `duration`, `int64`, `timestamp` |
| `ceph_utime` | Ceph `utime_t` text `2026-12-27T10:15:02.123456+0100` | `timestamp` |
| `len` | Member count of an array or object | `uint64` |
| `exists` | True when the path selects a node, false otherwise | `bool` |
| `hash` | 16 hex digits of the HMAC-SHA-256 of a scalar, keyed with a random key per broker session, so a guessed object name cannot be tested against it; offline `test` uses plain SHA-256. Objects and arrays are refused | `string` (max_length ≥ 16) |

An enum field matches the value's text against `values`.

### Paths

| Step | Selects |
| --- | --- |
| `.` | The current node (a whole path). |
| `.name` | Member `name`; names start with a letter or `_` and contain letters, digits, `_` and `-`. |
| `.["any key"]` | Member with any key, as a JSON string. |
| `.{b}` | Every member, binding its key to `b`. |
| `[*]` | Every array element. |
| `[{b}]` | Every array element, binding its index to `b`. |
| `[member=value]` | The first element whose `member` equals `value` (a name, a number or a JSON string). |

Paths in `foreach` and `join.index` may fan out. All other paths select at
most one node. Quote paths that contain `{` or `[` in flow mappings:
`path: '.{group}.{counter}'`.

## Records on the wire

Each record type becomes a proto3 message in package
`policy.<name>.v<major>`, with your field numbers and explicit presence. The
engine encodes fields in ascending number order, so equal values give equal
bytes. Enum types are nested in the message: field `units` with values
`[none, bytes]` becomes enum `Units` with `UNITS_UNSPECIFIED = 0`,
`UNITS_NONE = 1` and `UNITS_BYTES = 2`. `process_ref` fields import
`broker.v1.ProcessRef`.

A record ID is the instance lifetime token, then each identity value, joined by
`/`. Strings are percent-escaped, so each byte costs at most three; numbers
cost at most 20. For socket sources the lifetime token is the peer process
start token, so a daemon restart yields new IDs. File sources have no token.
The validator proves the ID fits 1024 bytes from the declared `max_length`
values.

**Compatibility.** Never change a field's `id` or type, never reorder enum
values, and list retired IDs in `reserved`. Raise the major version for an
incompatible change; it changes the record package.

## Sensitive data

Some commands reveal object names or configuration values; their class is
`read_sensitive`. The user's grant leaves `read_sensitive` off until the user
opts in for each connection. Without it the engine does not send those
requests at all, omits `sensitive` fields, and reports
`LIMITATION_CODE_SENSITIVE_OMITTED`. `brokerctl policy test --grant-sensitive`
shows the output with the opt-in.

## Limitations

A collection never fails as a whole because one instance or value is bad. It
reports limitations instead: a code, the policy pointer, the instance labels,
the request, the response pointer of the first occurrence, and a count.
Limitations never contain response values or daemon error text.

| Code | Cause |
| --- | --- |
| `BUSY`, `TIMEOUT`, `DENIED`, `UNAVAILABLE` | The exchange failed. |
| `COMMAND_BUDGET` | The command budget of the socket is used up by the rules of this session; the request was not sent and the daemon is not busy. See [the command budget](#the-command-budget). |
| `TOO_LARGE` | The response exceeded its cap. |
| `UNPARSABLE` | Not JSON, nested deeper than 64 levels, or more than 1,048,576 values. |
| `FIELD_INVALID` | A present value did not convert. |
| `MISSING_REQUIRED` | A required or identity field was absent; the record was dropped. |
| `IDENTITY_CONFLICT` | Two records had the same ID; the later one was dropped. |
| `TRUNCATED` | `max_records` or `max_bytes` stopped the collection. |
| `INSTANCE_LIMIT` | More instances matched than `max_instances`. |
| `SENSITIVE_OMITTED` | Data needed the `read_sensitive` opt-in. |

Any limitation other than `SENSITIVE_OMITTED` marks the collection partial.

## Fixtures

A fixture directory replays one poll at the level of source exchanges, so the
same fixtures will also test WebAssembly collectors.

```text
fixtures/
  instances.yaml        # the instances discovery found
  osd.0/                # one directory per instance
    perf.json           # raw response of request "perf"
    ops.error           # or a simulated failure: {code: timeout}
```

`instances.yaml` lists `source`, `path` (must match a glob of the source),
`dir`, and for sockets an optional `peer` with `pid`, `start_token`,
`host_id`, `boot_id` and `namespace`. Every request of the instance's source
needs exactly one `.json` or `.error` file; other files are rejected. Error
codes are `busy`, `timeout`, `denied`, `too_large` and `unavailable`.

Save real responses with the daemon's own client, for example
`ceph daemon osd.0 perf dump`, and remove anything you would not publish.

## Limits

| Limit | Value |
| --- | --- |
| Canonical policy size | 256 KiB |
| Sources, requests, record types, fields | 8, 16, 16, 64 |
| Globs and owners per source | 8 and 8 |
| Instances per source | 512 (default 128) |
| Bindings per path, path length, path steps | 3, 256 bytes, 16 |
| String `max_length`, enum values | 4096, 64 |
| Record ID | 1024 bytes |
| Records and bytes per collection | 65,536 and 8 MiB |
| Response nodes and depth | 1,048,576 and 64 |
| Distinct limitations per collection | 256 |
| Mapping work | Linear: each `foreach` match evaluates each field once; request paths and join entries are evaluated once per response |

The mapping language has no loops, recursion or expressions. Its cost is
bounded by the response size times the number of fields, which a test checks
on adversarial input. Joins with the same request and index path share one
index. Values are refused by their raw length before they are decoded. JSON
`null` counts as absent. Enum numbers without a name are refused, in policies
and grants alike. Limitations in record metadata carry no response pointer,
since its keys come from the response.

## Commands

```text
brokerctl policy validate [--format text|json] FILE...
brokerctl policy test FILE --fixtures DIR [--golden FILE [--update]] [--grant-sensitive]
brokerctl policy schema
```

`validate`, `test` and `schema` work offline and use the same validator,
catalog and mapping engine as the broker. Flags may come before or after the
file. `validate` and `test` exit with status 1 on any problem: invalid policy
or fixtures, a differing golden file, or, without `--golden`, a partial
collection (a golden file pins expected limitations). Problems print with
every control character escaped, so a file cannot drive the terminal.

## Loading policies into a broker

```text
brokerctl policy run FILE --collection-grants GRANTS.yaml [--host user@host | --broker PATH]
```

A broker reads nothing for a policy unless its launch grant covers the
policy's sources. The grant is fixed when the broker starts
(`--collection-grants`, a base64url `CollectionGrants`, set by
`bootstrap.Options.CollectionGrants` or `client.LocalOptions.CollectionGrants`)
and no request can widen it. Without a grant, the `collection.policy`
capability is `CAP_POLICY_DENIED` and policies only validate.

```yaml
sources:
  - kind: ceph_admin_socket
    path_globs: ['/var/run/ceph/{cluster:name}-osd.{osd:uint}.asok']
    owners: [ceph]
    data_classes: [read]        # add read_sensitive only after the user opts in
    min_interval: 30s           # optional; raises the policy's polling floor
```

A grant entry covers a policy source of the same kind when every policy glob
lies inside a grant glob, the owners resolve to granted users, and they share
a data class. Requests of classes the grant lacks are not sent and are
reported as `sensitive_omitted`; a source no entry covers refuses the load
with `not_granted` and a pointer to the source.

`client.LoadPolicy` registers one probe per record type, named
`policy.<name>.<record_type>`, with `Descriptor.record_type` naming the
message in the returned schema; `LoadedPolicy.Decode` decodes
`Record.payload`. Loading the same policy again returns the same handle; a
different policy of the same name is refused until the first is unloaded. At
most 16 policies load per session. `UnloadPolicy` removes the probes at once:
watches end with `RESYNC_REQUIRED` "collection policy was unloaded". A broker
that predates policies answers `UNSUPPORTED`.

Sources run on Linux only. The broker reads:

- files through a no-follow open in a directory whose every ancestor is owned
  by root or a granted owner and is not writable by others unless sticky, and
  whose symbolic links are root-owned; never a FIFO, device or symbolic link,
  never on procfs, sysfs, cgroupfs, debugfs, tracefs, bpffs, devpts, efivarfs,
  pstore, securityfs or a bind mount of `/proc`, `/sys` or `/dev`; and never
  below the refused paths above; a refused root's device is refused only when
  that root is its own mount;
- admin sockets owned by a granted user, whose peer (`SO_PEERCRED`) is a
  granted user, and whose process lifetime is unchanged since discovery.

Each distinct catalog request is sent to one socket at most once per minimum
interval (at least 5 s), shared by every policy of the session, with one
exchange per socket at a time; failures are cached the same way. A shared
exchange runs with the engine's limits (the catalog's response cap, 1 s to
connect, 5 s to answer); each policy then applies its own cap and waits only
its own timeout, so one policy's small limits never fail another's request.
Commands are budgeted per socket: see [the command budget](#the-command-budget).
The limits are per
broker session: N sessions on one host can send N times as much, and each
pays its own parsing cost (about one core and the 128 MiB budget for 16
hostile policies). A file read that does not end within the policy's request
timeout, as on a hung NFS, FUSE or pmxcfs mount, reports `timeout`; no
second read of that path starts until the first one ends, and its reserved
memory is released at the timeout.

### The command budget

A socket gets at most 30 commands in any sliding minute, over all policies of
a session, whatever the arguments. This is a hard cap: nothing, including a
policy that loads later or loads again and again, goes above it. The budget is
shared fairly:

- Commands are charged to the policy name, not to its load handle. The charge
  of an unloaded policy stays in the total until its minute is over. A policy
  that loads takes over the charges of every policy that was loaded before it
  and left within the last minute, so unloading and loading again, also under
  a new name, behaves as one policy: after an edit and reload the policy waits
  at most one minute for commands it already used, and the limitation text
  names rules unloaded within the last minute. Older policies keep their
  share.
- The share of a policy is 30 divided by the number of loaded policies that
  read sockets. A policy below its share gets a command while the total is
  below the cap. A policy above its share gets one only if enough room stays
  for the unused shares of the other loaded policies. A policy that loads
  later therefore waits at most one minute for its share, and no policy can
  starve another.
- Within one policy, the distinct requests to a socket are guaranteed an
  equal part of the policy's share, and a request that has used nothing keeps
  one command free from its siblings. Beyond the share, the room goes to the
  requests in turn, the least used first.
- A refused request is not sent and reports `COMMAND_BUDGET`
  (`policy: command_budget`), never `busy`. Only the policy that starts an
  exchange pays for it, and a refusal is never shared: a policy with room that
  asks the same question runs it itself. Policies that ask the same question
  within its interval share an admitted answer free.
- If the share is smaller than what a policy needs, for example with 16
  policies and an example that needs 11.5 commands per minute, the policy gets
  its requests in the order they come, not a rotation: the load reply warns
  that the budget is too small, and some requests report `command_budget`
  until policies are unloaded or rates are lowered. The count of policies
  includes every loaded policy that reads sockets, whatever socket it reads,
  because the engine does not match a policy's globs against a socket at that
  place. Policies loaded later lower the share of those loaded earlier; the
  list result does not show the present share.

A request runs at most once per effective interval: the largest of
`interval.min`, 5 s and its `refresh.every`. Per-lifetime requests count as
zero. `policy validate`, `policy run` and the broker's validate and load
actions warn with the calculation when a source needs more than half of the
budget on its own, so two such policies fit side by side. The Ceph example
needs about 11.5 commands per minute and socket.

### Known limits

- The peer check sees the process that called `listen()`. A granted owner
  that hands its listening socket to another process, as systemd socket
  activation does, lets that process answer. Ceph daemons listen
  themselves.
- The grant travels in the broker's command line, like the filesystem and
  service grants, so local users can read it with `ps`. It holds paths,
  owners and classes, never secrets. Standard input carries the broker
  protocol and the SSH bootstrap starts the broker with arguments only, so
  another channel would cost a second, per-platform startup handshake.
- One connection carries at most six watches at once (the protocol's 8 MiB
  connection window over 1 MiB per stream). Watch the record types a view
  needs, or call `LIST` per record type; every record type of a policy
  shares one collection, so listing them costs one poll.
- The Ceph example identifies an operation by cluster, OSD and start time,
  which stay stable across sessions; `hash` output is keyed per session and
  belongs in no identity that must outlive it.
- A loaded policy's reply, and the list of all loaded policies, must fit
  480 KiB; a larger load is refused before anything registers. Each record
  type's metadata lists only the limitations of its record, its requests
  and their sources. Identical
requests in one policy are sent once per poll. One memory budget (128 MiB)
covers cached responses, parsed values and join indexes of all policies; a
read that would exceed it reports `memory_limit` instead of waiting. One
collection does at most 2^27 units of work (inspected values and hashed,
decoded or compared bytes), then stops with `work_limit`. A collection has
4.5 s, below the runtime deadline, so a slow source yields a partial result.
