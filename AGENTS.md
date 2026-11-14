# Engineering contract

Standalone Go module. Set GOWORK=off for Go commands.
Use Go 1.27.4 or newer. CI and tooling pin Go 1.27.4 with GOTOOLCHAIN=local; put that toolchain on PATH.
Use generated Protobuf and native operating-system interfaces. Never parse human-facing command output for telemetry.
No default listener, elevation, arbitrary command API, or environment collection.
Bound queues, histories, requests, and subscriptions. Report loss and partial visibility.
Each agent owns only assigned files. Do not run build, lint, formatting, or tests mid-flight: integration owner runs checks after handoff.
Do not commit, push, or modify go.mod/go.sum unless assigned. Report dependencies to integration owner.
Runtime proof, not cross-compilation, determines platform support.
