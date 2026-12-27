# Native service control

## Scope and support

Service control is a dedicated typed unary API: `service.control`, `OPERATION_SERVICE_CONTROL`, and `ServiceControlRequest` / `ServiceControlResult`. It is separate from read-only service observations, PID-based process actions, filesystem reads, and package inventory. Control results do not enter telemetry snapshots, caches, diffs, or history.

The native implementation targets **Linux, systemd, and the local system bus only**: `manager = "systemd"`, `scope = "system"`. Non-Linux platforms explicitly report `UNSUPPORTED`. A Linux host without the required system bus or systemd manager does not gain a substitute provider. User-session managers, launchd, Windows SCM, remote D-Bus targets, and arbitrary executors are outside this API.

Only already-loaded units are eligible. The broker calls `GetUnit`, then checks that the native `Id` exactly matches the requested canonical name. Aliases do not silently resolve into authority for a different canonical unit. The broker does not call `LoadUnit` or manager `StartUnit` to load an arbitrary unit file. A grant does not load or create its units.

The four actions are `START`, `STOP`, `RESTART`, and `RELOAD`. Reload means the unit's native reload operation, not manager reload or daemon re-execution. The broker calls the loaded unit object's method with fixed job mode `fail`, which refuses destructive replacement of conflicting jobs.

No service action runs a shell, `systemctl`, `sudo`, or an arbitrary command. SSH bootstrap has its own deployment lifecycle; it is not a service-action shell fallback.

## Independent startup authority

The default is **inspection only**. Empty service grants authorize no mutation, even when the broker can inspect native state. When the native facility is available but grants are empty, the control capability reports `CAP_POLICY_DENIED` and explains that inspection remains available.

The operator supplies service grants when launching the broker:

- `client.LocalOptions.ServiceGrants` for `client.Local`.
- `bootstrap.Options.ServiceGrants` for `client.Remote` / SSH bootstrap.
- `broker --service-control-policy ENCODED_POLICY` for direct startup.

Both SDK launch paths use the public policy codec and pass the encoded argument only when nonempty. The policy is bounded ASCII data, not executable text. Requests cannot add grants or broaden startup authority. The native service stores an owned copy of its grants.

`FilesystemRoots` does not authorize service control. `AllowProcessControl` defaults to `false` and independently controls PID-based actions through `--allow-process-control`. Service grants do not enable process control, and process authority does not enable service control. SSH authentication, deployment directories, and filesystem root grants imply neither authority. See [filesystem operations](filesystem.md) for the separate filesystem policy.

A broker grant is necessary but not sufficient. The current OS identity must also have native systemd manage-units permission. `AllowedActions` reports broker grants, not proof that native authorization will succeed. The broker does not elevate, alter native policy, request interactive authorization, or launch an authentication prompt. Native denials remain denials.

## Public grant codec

Import `github.com/omniviewdev/systems-broker/pkg/servicecontrol`. The public API is:

```go
type Grant struct {
    Manager           string                    `json:"manager"`
    Scope             string                    `json:"scope"`
    Units             []string                  `json:"units,omitempty"`
    Actions           []v1.ServiceControlAction `json:"actions"`
    AllSystemServices bool                      `json:"allSystemServices,omitempty"`
}

func ValidateGrants(grants []Grant) error
func EncodePolicy(grants []Grant) (string, error)
func DecodePolicy(encoded string) ([]Grant, error)
```

`v1` is `github.com/omniviewdev/systems-broker/api/v1`. `ValidateGrants` checks the policy without contacting a native manager. `EncodePolicy` validates and serializes the `{"grants":[...]}` envelope as unpadded URL-safe base64. `DecodePolicy` validates the encoded envelope and returns owned grants. Empty grants encode as an empty string; an empty encoded string decodes to no grants.

Limits and rejection rules:

| Item | Rule |
| --- | --- |
| Grants | At most 8; only `systemd` / `system` |
| Units | At most 64 total; each nonempty and at most 255 bytes |
| Actions | 1–4 distinct known, nonzero actions per nonempty grant |
| Unit selection | Exact names, or one exclusive `allSystemServices` grant with restart only and no unit list |
| Duplicates | Repeated actions or units are rejected, including units repeated across grants |
| Policy size | At most 12 KiB decoded JSON and 16 KiB encoded argument |
| JSON | Exact field names; unknown fields, duplicate fields, and trailing JSON are rejected |

Unit names must pass the codec's native-name validation. Names use ASCII unit-name characters and a recognized systemd suffix; non-ASCII native bytes require systemd escaping. NUL, controls, slashes, wildcards, and empty template instances such as `worker@.service` are rejected. An exact instantiated unit such as `worker@blue.service` is not a pattern. Even a syntactically valid name must match an already-loaded canonical native `Id` at operation time.

`AllSystemServices` explicitly permits restart of any loaded canonical system `.service` without knowing names before launch. It does not cover timers, user units, aliases, or other actions. Each request still selects one exact unit, and the broker rechecks its eligibility before submission.

This decoded JSON example grants **restart only** for one operator-owned demo unit:

```json
{
  "grants": [
    {
      "manager": "systemd",
      "scope": "system",
      "units": ["systems-broker-demo.service"],
      "actions": [3]
    }
  ]
}
```

The JSON uses the numeric Go enum encoding: start `1`, stop `2`, restart `3`, reload `4`. It is not Protobuf JSON with symbolic enum strings. Do not pass decoded JSON directly to `--service-control-policy`; pass the string returned by `EncodePolicy`. Prefer typed grants in SDK callers so launch code handles encoding.

For a caller constructing direct broker arguments, use the public API rather than manual base64 or string interpolation:

```go
encoded, err := servicecontrol.EncodePolicy(grants)
if err != nil {
    return err
}
args := []string{"--stdio"}
if encoded != "" {
    args = append(args, "--service-control-policy", encoded)
}
```

Here `grants` is `[]servicecontrol.Grant`, and `args` is an argument vector for a trusted broker executable, not shell text. Do not log policy documents as diagnostics merely to explain a validation error.

## Typed SDK: inspect, confirm, execute once

Inspection returns fresh whitelisted state, `AllowedActions`, and a lifetime-qualified reference. A UI must obtain explicit confirmation for the exact target and action before calling `ServiceExecute`. Neither the SDK nor the wire request supplies a confirmation dialog or a confirmation boolean.

The following helpers use the current public API. The launch helper grants only a restart on the demo unit. It leaves filesystem roots empty and process control disabled. Use only a preconfigured, already-loaded, expendable unit whose effects the operator understands.

```go
package example

import (
    "context"
    "fmt"
    "slices"

    v1 "github.com/omniviewdev/systems-broker/api/v1"
    "github.com/omniviewdev/systems-broker/pkg/client"
    "github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

func OpenDemoClient(ctx context.Context, brokerPath string) (*client.Client, error) {
    return client.Local(ctx, brokerPath, &client.LocalOptions{
        ServiceGrants: []servicecontrol.Grant{{
            Manager: "systemd",
            Scope:   "system",
            Units:   []string{"systems-broker-demo.service"},
            Actions: []v1.ServiceControlAction{
                v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART,
            },
        }},
    })
}

func RestartConfirmed(
    ctx context.Context,
    c *client.Client,
    confirm func(*v1.ServiceControlInspectResult, v1.ServiceControlAction) bool,
) (*v1.ServiceControlExecuteResult, error) {
    inspected, err := c.ServiceInspect(ctx, &v1.ServiceControlInspectRequest{
        Manager: "systemd",
        Scope:   "system",
        Unit:    "systems-broker-demo.service",
    })
    if err != nil {
        return nil, err
    }
    action := v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART
    if !slices.Contains(inspected.GetAllowedActions(), action) {
        return nil, fmt.Errorf("restart is not granted")
    }
    if confirm == nil || !confirm(inspected, action) {
        return nil, fmt.Errorf("confirmation declined; no action submitted")
    }
    return c.ServiceExecute(ctx, &v1.ServiceControlExecuteRequest{
        Target: inspected.GetReference(),
        Action: action,
    })
}
```

The caller owns the client and must close it. For SSH, supply the same `ServiceGrants` through an otherwise configured `bootstrap.Options`, then call `client.Remote`; see [bootstrap](bootstrap.md) for authentication, host verification, and deployment requirements.

The confirmation callback must show the exact canonical unit, manager, scope, action, observed state, and limitations. It must collect a real operator decision, not return `true` unconditionally. Optional state fields have presence: omitted values are not empty strings or PID zero observations. `MainPid` is an observation, not a process-control target.

The helper makes one execution call. Its returned error is not permission to retry. Display `Submission`, `Outcome`, `Job`, `NativeResult`, `Recovery`, optional `After`, and `Limitations` separately. A successful Go call means a typed result arrived; it does not mean the native operation succeeded. Require `SERVICE_CONTROL_OUTCOME_SUCCEEDED` for native job completion success.

Older peers receive a structured unsupported result rather than a process-action or shell fallback. Typed SDK methods require a dedicated matching unary result and reject malformed or cross-domain responses.

## Reference and native lifetime rules

`ServiceControlRef` contains the broker `InstanceId`, `Manager`, `Scope`, canonical `Unit`, and `ManagerGeneration`. The generation is the systemd manager's unique D-Bus owner from `GetNameOwner`, not a wall-clock timestamp or a unit-state revision.

Execution requires the same broker instance, the same current manager owner, the exact canonical loaded unit, and the granted action. The broker addresses the unique manager owner and checks identity again immediately before submission. Reconnecting to a new broker does not preserve references. A manager-owner change requires a fresh inspection and a new operator decision, not an automatic execute retry.

The broker also pins the system bus lifetime using D-Bus `GetId`. This matters because unique owner names can be reused after a bus restart. Once a different system bus lifetime is observed, service control remains stale for that broker lifetime. Restart the broker before inspecting and confirming again; merely obtaining another reference from the old broker is insufficient.

These checks prevent silent lifetime substitution. They do not lock unit state, freeze dependencies, or make the confirmation-to-execution interval atomic. Native state can change after inspection.

## Submission, completion, and uncertainty

Before submission, the broker subscribes to native job signals and manager-owner changes. It correlates `JobRemoved` with the submitted job's ID, path, and unit. Returning a job path establishes **submission**, not completion.

| Evidence | Meaning |
| --- | --- |
| `SUBMITTED` | Native reply returned a valid job reference; completion can still be unknown |
| `NOT_SUBMITTED` | A recognized native rejection established no submitted job |
| Submission `UNKNOWN` | The broker could not establish whether submission occurred |
| Outcome `SUCCEEDED` | Correlated native terminal result was `done` |
| Outcome `CANCELED` | Native manager reported `canceled`, not merely UI cancellation |
| Outcome `TIMED_OUT` | Native manager reported `timeout`, not merely expiration of the caller's wait |
| Outcome `FAILED` | Another native terminal result, including `failed`, `dependency`, or `skipped` |
| Outcome `UNKNOWN` | Completion evidence was unavailable or lost |

The exact bounded native terminal label is preserved as `NativeResult`. Fresh `After` state, when available, is separate evidence: an active unit does not prove that this job succeeded, and an inactive unit does not prove that no action ran.

For an accepted service restart, `Recovery` reports whether the broker observed a new running activation, another failure, a timeout, or unavailable evidence. This is separate from job completion. A new running sample is not a guarantee of future health. Fresh inspection can include native result, exit status and times, invocation ID, and a verified main process link. A numeric PID alone is not a verified link.

Caller cancellation, broker shutdown, wait expiry, bus disconnect, manager-owner loss, and relevant signal loss can leave completion unknown after possible submission. If terminal evidence already arrived, cancellation does not erase it. Otherwise, the result preserves `UNKNOWN` when delivery remains possible. A lost client connection may instead yield only an SDK transport or context error; that error does not establish that no action occurred.

**Never retry automatically after an unknown outcome, native failure, cancellation, or transport error.** Reinspect and reconcile native state and job evidence before any new, explicitly confirmed action. A second restart can have new side effects even when the first response was lost.

Canceling the UI request only stops waiting. The broker does not call `CancelJob`, roll back a transaction, or undo a completed action. Submitted jobs remain owned by systemd and may continue after the client disconnects.

## Bounds, metadata, and cleanup

- At most **4 operations** are admitted concurrently, including native capability work. Additional admissions fail with `RESOURCE_EXHAUSTED` rather than accumulating an unbounded queue.
- Without a caller deadline, an operation has a **10-second** budget. A caller deadline can request a longer wait, capped at **30 seconds**, or shorten it. Connection setup, inspection, submission, job observation, and up to 2 seconds of restart verification share that budget.
- Each optional native property read is bounded to 300 milliseconds within the operation budget.
- Each execution signal queue holds at most 64 events. Relevant evidence loss produces uncertainty, not invented success.
- Native control results are capped at **8 KiB**, also subject to the runtime's effective encoded response budget. Execution requires a **2 KiB evidence allowance before mutation**. Optional `After` state may be omitted to fit, with an explicit limitation. Submission and outcome evidence are not replaced with a misleading empty success.

The broker reads only selected native unit properties, never `GetAll` on the service interface. It does not collect service environments, command lines, arbitrary properties, or unit-file contents. Unavailable or out-of-bounds optional properties produce limitations instead of fabricated values.

Each operation owns its native bus and bounded signal resources. Completion and errors close those resources. Broker shutdown revokes admission, interrupts owned waits, and releases owned connections. Closing the client or broker does not stop independently owned units or cancel submitted jobs.

Service actions can start or stop processes, interrupt availability, and trigger native dependency transactions. An exact target grant is not a sandbox around all effects of that unit or its dependencies. Use an operator-owned demo unit for acceptance work, not a production service. Cleanup of that unit and any test fixture belongs to the operator; broker resource cleanup does not restore prior service state.

## Acceptance status

The reviewed Linux arm64 working tree passed real non-root SSH deployment, native loaded-unit inspection, an explicitly granted harmless demo-unit restart with correlated `SUBMITTED` / `SUCCEEDED` / `done` evidence, native permission rejection for a different broker-granted unit, broker-policy rejection for an ungranted unit, and owned-session cleanup. See [recorded management acceptance](evidence/console-management-native-arm64.json).

Affected backend race suites passed on Darwin and native Docker Linux arm64; whole-module golden lint reported zero issues for Darwin, Linux, and Windows arm64 analysis. Bus/manager replacement, cancellation uncertainty, response reservation, and contradictory-result handling have deterministic regression coverage. This does not claim a new live fault-injection campaign, distribution-wide coverage, Windows runtime proof, or native service control outside Linux systemd.
