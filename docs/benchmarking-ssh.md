# SSH bootstrap, upload, and server-egress-delay evidence

`tests/integration/run.sh` can run both real SSH measurements before its owned, pinned-key Linux fixture is removed:

1. `tests/benchmarks/ssh/run.sh` copies the actual integration broker executable through an authenticated SSH session. This is an **isolated transport upload**, not a timed internal stage of `bootstrap.Connect`.
2. Existing `tests/benchmarks/live.sh --ssh` records public SDK `bootstrap.Connect`, protocol handshake, idle, inventory, and monitoring observations separately. See [live measurement semantics](benchmarking-live.md).

No new production bootstrap API, broker limit, telemetry shell parser, SSH server, published credential, or simulated latency/result is added. The ordinary integration command remains unchanged when the new variables are unset.

## One command per condition

Run from the module root with Docker available. Select the actual Go 1.27.4 installation in `PATH`, because the benchmark launchers intentionally use `GOTOOLCHAIN=local`:

```sh
GO1274_ROOT=$(GOWORK=off GOTOOLCHAIN=go1.27.4 go env GOROOT)
export PATH="$GO1274_ROOT/bin:$PATH"
```

Choose new output filenames. Their parent directory must already exist. These two independent invocations each build real artifacts, create an owned SSH fixture, run the upload measurement, run the public SDK measurement, and remove the fixture:

```sh
GOWORK=off GOTOOLCHAIN=local \
  BROKER_TEST_BENCH_RESULT=docs/evidence/ssh-egress-0ms.ndjson \
  BROKER_TEST_SSH_DELAY_MS=0 \
  bash tests/integration/run.sh -run '^$'

GOWORK=off GOTOOLCHAIN=local \
  BROKER_TEST_BENCH_RESULT=docs/evidence/ssh-egress-50ms.ndjson \
  BROKER_TEST_SSH_DELAY_MS=50 \
  bash tests/integration/run.sh -run '^$'
```

`-run '^$'` skips integration test execution, not the real fixture or either benchmark. Omit that flag to run the normal integration suite before the optional benchmark hook. Extra arguments continue to go only to `go test`; the hook uses a bounded fixed controller configuration.

Each invocation creates a pair:

- `BROKER_TEST_BENCH_RESULT`: unchanged live-controller NDJSON, including `startup.bootstrap_elapsed_ns`, `startup.handshake_elapsed_ns`, native environment, monitoring, cleanup, and `run_end`.
- `BROKER_TEST_BENCH_RESULT.upload.ndjson`: isolated upload NDJSON, including the actual artifact manifest/size/SHA-256, copied bytes, raw monotonic durations, runner environment, server image ID, imposed server-egress-delay condition, cleanup confirmation, and `run_end`.

Each file is append-never and created with private permissions. Existing paths and symlinks are refused. Upload and live measurements use separate run IDs and SSH connections; preserve both files as one condition, matching their actual artifact digests and server image ID. Standard output can include Docker, integration, upload, and live output; the two result files are the raw JSON evidence. Do not treat combined standard output as one NDJSON stream.

The upload runs before the SDK controller. Both send real artifact bytes, so later work may see warm filesystem/page caches. Bootstrap's kept broker, which is off here, does not establish cold OS, disk, SSH-server, or CPU caches. Separate fresh containers isolate session-owned files, not every underlying host cache.

## Environment contract

| Variable | Contract |
| --- | --- |
| `BROKER_TEST_BENCH_RESULT` | Optional new live-result path. Enables the upload and live hook while the integration fixture is alive. Its companion path appends `.upload.ndjson`. Empty/unset preserves ordinary integration behavior. |
| `BROKER_TEST_SSH_DELAY_MS` | Optional canonical decimal integer `0..250`, default `0`. `0` does not modify qdiscs or add `NET_ADMIN`. Positive values explicitly request `NET_ADMIN` and `tc netem` on this invocation's Docker container `eth0` only. Applies to integration tests too, if they run. |
| `BROKER_TEST_BENCH_HARDWARE_LABEL` | Optional truthful operator declaration, default `unknown`. The live controller accepts 1–256 bytes. |
| `BROKER_TEST_BENCH_VIRTUALIZATION_LABEL` | Optional truthful operator declaration, default `Docker SSH fixture; underlying hardware/VM unknown`. The live controller accepts 1–256 bytes. |
| `BROKER_TEST_SSH_IMAGE_ID` | Exported by the harness to the upload controller with the actual built server image ID. Also passed to the live controller's config. Do not supply a guessed image ID. |

The hook reuses the existing harness-only `BROKER_TEST_SSH_ADDR`, `BROKER_TEST_SSH_USER`, `BROKER_TEST_SSH_KEY`, `BROKER_TEST_KNOWN_HOSTS`, `BROKER_TEST_MANIFEST`, and `BROKER_TEST_ARTIFACTS`. It creates no long-lived credentials. Do not reuse the exported paths after the harness exits: its keys, artifacts, and SSH endpoint are deleted. The upload launcher is also callable directly while that same owned fixture environment is alive:

```sh
bash tests/benchmarks/ssh/run.sh /tmp/broker-upload-new.ndjson
```

The default container retains the existing 2-core quota, 768 MiB memory limit, 2048 task limit, and 8192 open-file limit. These are fixture controls, not changes to broker runtime/SDK limits. Existing `BROKER_TEST_SYSTEMD=1` remains a separate, privileged integration opt-in; it is not required for either SSH measurement.

## Delay is not RTT

The image includes `iproute2`. For a positive delay, the harness runs `tc qdisc add dev eth0 root netem delay Nms` **inside its newly created container** after SSH readiness, before tests and measurements. It neither changes a host interface nor adds ingress redirection, loss, jitter, bandwidth restriction, or a second endpoint delay. Failure to add the qdisc fails the run; there is no silently undelayed fallback.

`Nms` labels configured **server-egress delay**, including server responses and TCP acknowledgments. It is not a measured RTT, a symmetric `Nms` link, or an assumed `2*Nms` RTT. Docker port forwarding, the host/VM network path, scheduling, TCP, and SSH flow control also affect timings. `round_trip_delay_ms` stays JSON `null`; no RTT probe is inferred or invented.

Removing the owned container removes its interface/qdisc. The harness adds `NET_ADMIN` only for a positive explicit delay; it does not add host networking or a host network namespace. Existing privileged systemd mode is a distinct operator choice.

## Timing boundaries

The upload controller uses a 90-second context, a 15-second TCP/SSH-connection deadline, and no broker session. Its `upload.timings_ns` contains completed or attempted measured stages; missing stages are not zero-duration observations:

- `bounded_inputs_and_local_integrity`: bounded credential/manifest reads and verification of the actual local artifact. This is outside transport upload timing.
- `tcp_and_authenticated_ssh`: TCP dial plus pinned-host-key SSH authentication, before opening a transfer session.
- `ssh_session_and_remote_private_destination_ready`: SSH session/exec setup through a bounded `READY` response after remote `mktemp`.
- `isolated_io_copy_n`: actual client `io.CopyN(stdin, artifact, artifact.Size)`. Its byte count is `artifact_bytes_copied`. A successful return can precede remote receipt because SSH/kernel buffering exists.
- `remote_integrity_cleanup_ack_and_exit_after_copy`: time after `io.CopyN` returns through stdin EOF, remote byte-count/SHA-256 verification, remote cleanup acknowledgment, stdout EOF, and successful SSH-session exit.
- `copy_to_remote_verified_cleanup_and_exit`: copy start through that verified successful exit. This includes remote verification, cleanup, acknowledgment, and network delay; it is not pure link transmission time.

The isolated copy mirrors the SDK's `io.CopyN` artifact write, but uses its own fixed fixture protocol and SSH session. It does not include native discovery, bootstrap lifecycle preparation, reconciliation, broker launch, or SDK handshake. Do not subtract it from a separate `Connect` call or claim the independent timings partition one connection.

The existing public SDK live controller runs one session with `--idle 15s --observe 15s --timeout 5m`. Its existing one-second ordinary-watch interval, 250 ms slow-consumer interval, five-second unary deadline, and bootstrap/handshake deadlines remain unchanged. The longer whole-run bound leaves room for imposed delay, instrumentation, and inventories; observation windows include many delayed responses. No broker or SDK queue/polling limits change to force success or backpressure. A timeout is a failed observation, not a performance threshold or fabricated measurement.

## Integrity, bounds, privacy, and cleanup

The host key comes from the existing trusted Docker control-plane pin, never unauthenticated `ssh-keyscan` or trust-on-first-use. The upload tool reads one exact fixture address/key entry and rejects a mismatched address, additional entries, or host-key markers. Authentication uses the existing non-root fixture account and in-memory private-key signer. No password, agent, PTY, forwarding, or public-key material enters the evidence.

Private-key and host-pin inputs are capped at 64 KiB, the manifest at 1 MiB, and the actual executable at 128 MiB. `os.Root` confines local input/artifact opens; escaping symlinks are rejected. The executable must be a regular file of the manifest size, and its actual local SHA-256 must match before transfer. The owned harness emits a single Linux artifact; a multi-artifact manifest is rejected instead of guessing an architecture. Its unsigned integration manifest protects integrity, not publisher provenance.

The fixed remote command sets `umask 077`, creates one private `mktemp` directory under `/tmp`, reads exactly the declared number of artifact bytes into that directory, checks byte count and SHA-256, sets owner-only executable mode, then removes the file and directory. It does not run the uploaded executable. `VERIFIED` is emitted only after removal; the controller additionally requires stdout EOF and a zero session exit before setting `remote_integrity_cleanup_and_exit_confirmed=true`. Remote status lines are bounded at 256 bytes; stderr is drained/discarded with a byte count, not retained as unbounded text. No process or host telemetry comes from these fixed transfer/checksum commands.

Remote traps attempt owned-directory cleanup on normal exit and handled signals. Controller cancellation closes its connection, and the enclosing integration trap forcibly removes the owned container, containing any remaining transfer process or files even after a failed benchmark. The shell removes only this invocation's container, unique image tag, private key/build directory, and controller build directory. Cleanup failures make the command fail. Evidence files intentionally remain. An uncatchable host shutdown or unavailable Docker daemon can prevent shell cleanup; no benchmark claims otherwise.

Inspect both `run_end` records and cleanup fields. Missing output, a missing `run_end`, `status=error`, or an unconfirmed cleanup field is incomplete/failed evidence. An empty file can mean compilation failed before the controller ran. No tool-generated performance numbers exist until these commands actually execute. Protect raw evidence because native live measurements can still include host identities and limitations, even though SSH credentials are not emitted.

Focused tests for bounded inputs, host pins, status lines, local artifact integrity, and delay validation live in `tests/benchmarks/ssh/input_test.go`. Run them during the main verification phase, not while editing:

```sh
GOWORK=off GOTOOLCHAIN=local go test ./tests/benchmarks/ssh
```
