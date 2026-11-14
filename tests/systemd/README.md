# Native systemd integration

Run from the module root:

```sh
bash tests/systemd/run.sh
```

Requirements: Docker daemon in a **disposable Linux VM or disposable CI runner**, image-build network access, privileged containers, private cgroup namespaces, and a writable cgroup filesystem mounted by Docker at `/sys/fs/cgroup`. The runner uses `--privileged --cgroupns=private`, tmpfs mounts for `/run`, `/run/lock` and `/tmp`, and `/sbin/init` as container PID 1. These privileges are test infrastructure only. Do not run this against a production Docker daemon. Docker access is effectively root access to its VM.

No host D-Bus socket, host service directory, host cgroup root, source-tree runtime bind mount, network listener, SSH server, or Docker socket enters the container. The test container has `--network none`. Docker supplies its private writable cgroup mount; a read-only or unavailable mount is a hard failure, not grounds to fall back to host systemd. Docker Desktop needs a Linux VM whose Docker backend supports these privileges and writable private cgroups. Rootless Docker and restricted nested container environments may not support them.

The image builds the normal `./cmd/broker` executable and an integration-tagged SDK test binary from this module with `GOWORK=off`, `GOTOOLCHAIN=local`, Go 1.26.1 and `-mod=readonly`. No fake manager, recorded D-Bus fixture, alternate broker, or `systemctl` output supplies telemetry.

The test checks actual systemd PID 1 and reads the manager version over native D-Bus. Its separate infrastructure connection starts three cryptographically unique transient service units via `StartTransientUnit`. The SDK starts the unmodified read-only broker over stdio and checks:

- Structured service LIST and GET, source metadata, load/active/sub states, and MainPID against native D-Bus properties.
- Actual Requires and Wants edges to the two temporary dependency services.
- Rejection of broker-side service control without changing the running unit.
- Watch snapshot reconstruction and UPDATE events across native D-Bus StopUnit and StartUnit calls, including MainPID clearing and replacement.

The infrastructure pins transient units with `RefUnit` so inactive transitions remain observable rather than becoming garbage-collection deletions. Cleanup stops only its generated unit names and releases references, even after assertion failures. The runner removes its container and image on normal completion, failures and handled signals. A forcibly killed VM/runner also discards its isolated manager; no host service changes need undoing.

The workflow `.github/workflows/systemd-live.yml` runs this same command on Ubuntu for relevant pushes and `workflow_dispatch`. It does not use host transient units. Its definition alone is not runtime evidence.

To pass extra test-binary flags:

```sh
bash tests/systemd/run.sh -test.run '^TestSystemdNativeServices$'
```

No native execution was performed while authoring this harness. Runtime support remains unverified until this command succeeds. If Docker cannot boot systemd, the runner fails and prints the actual init logs, alongside readiness errors. Retain that output as the environment's observed failure; do not replace it with simulated D-Bus proof. The opt-in Go test skips without `BROKER_SYSTEMD_LIVE=1`; that skip is explicitly not acceptance evidence.
