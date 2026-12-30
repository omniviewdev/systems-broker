# Network priorities for slow links: plan

Status: proposed plan, for review. Nothing in it is implemented. The [link scheduler contract](link-scheduler-contract.md) defines what the shared package promises. This plan describes the order of the work and how each step is proven.

## 1. Goal

The Proxmox VE and Ceph plugins of Omniview must stay usable over a slow link, for example a link of 800 ms round trip and 0.9 Mbit/s. On such a link today, a large transfer or a burst of background refreshes delays the action that a person waits for, and the health reads that tell whether a cluster is fine.

The goal is one shared scheduler, `pkg/linksched` in this module, that both plugins use. It puts actions of a person and health reads first, visible resources next, and background refreshes and large transfers last. It switches on by itself when the link is slow. On a fast link it changes nothing that a person can measure.

Why now: both plugins grow more views, and each new view adds traffic. Without one shared rule, each plugin would order its traffic in its own way, and the Omniview host could later not share one link between plugins.

## 2. Scope

In scope:

- the core package `pkg/linksched` and its wrappers for HTTP, streams and SSH, in this module;
- interfaces for views and budgets, with defaults that change nothing, tested with fakes;
- adapters in the Proxmox VE and Ceph plugins: a table from each network call to its class and resources, with a test that every call has an entry;
- visible resources in both plugins, where their pages allow it, from the plugins' own pages;
- a measurement of both plugins before and after, on simulated links.

Not in scope:

- any change of the plugin SDK or the Omniview IDE;
- any host part that collects views or calculates budgets;
- a check in the marketplace;
- a setting for a person to choose a link state or a class;
- probe traffic of the scheduler's own;
- any relaxed safety rule of a plugin.

Beside this work, and not part of it: a broker that can stay on a node between sessions, and a better upload of the broker. They touch this plan at one point only: the upload of the broker is a large transfer and goes through the scheduler's writer wrapper (contract, open decision 2).

## 3. Fixed gates

- **The implementation does not start before both of these are true:** the contract is approved in its pull request by the assigned reviewer, and the network baseline is recorded. "The implementation" means any code of the scheduler core, the wrappers or the adapters.
- **No optimization of any kind before the baseline is recorded.** This holds for every change that aims at less traffic or a faster page, also outside the scheduler.
- **An approval counts only for the version it approved.** A change in substance after the approval needs a new approval. Setting a number that the contract marks as waiting for the baseline, within its bounds, is not a change in substance.
- **Benchmarks run only on test systems with throwaway data.**

## 4. Phases

```mermaid
flowchart TD
    S[1. Link simulation and page scenarios] --> B[2. Baseline]
    A[3. Contract approval]
    B --> G{Gate}
    A --> G
    G --> C[4. Core and wrappers, release]
    C --> P[5. Adapters in Proxmox VE and Ceph plugins]
    P --> M[6. Measure again]
    M --> K[7. Later: SDK and IDE]
    K --> W[8. Later: marketplace check]
```

Phases 1, 2 and 3 run at the same time. Phase 3 does not wait for phase 2.

### Phase 1: link simulation and page scenarios

- **Result:** a link simulation in a private benchmark tool. One command runs it. The link part knows nothing of Proxmox VE or Ceph, so that other plugins can reuse it. Page scenarios open, refresh and close the pages of both plugins as a person would. Results come in a documented format.
- **Proof:** the simulation reproduces the configured round trip and throughput within a stated tolerance. A scenario run on a fast link and on a slow link gives stable numbers across repeated runs.
- **Waits for:** nothing.

### Phase 2: baseline

- **Result:** for each page and each refresh of both plugins, with unchanged code: calls, bytes, round trips, throughput and time. The profiles include a fast LAN and a slow link of 800 ms round trip and 0.9 Mbit/s. The main scenario has the broker already running on the node; the first upload of the broker is measured apart.
- **Proof:** recorded results in the documented format, with the method. The numbers that the contract marks as waiting for the baseline get their values from these results. The implementation sets them as parameters, within the bounds of the contract's section 9, and records them in its own pull request. The approved contract text is not edited for them.
- **Waits for:** phase 1.

### Phase 3: contract approval

- **Result:** the [contract](link-scheduler-contract.md) and this plan are approved in their pull request, with an answer to each open decision.
- **Proof:** the approval of the assigned reviewer on the pull request, for this version.
- **Waits for:** the reviewer.

### Phase 4: core and wrappers

- **Result:** `pkg/linksched`, `linksched/schedhttp`, `linksched/schedstream` and `linksched/schedssh` in this module, in one or more signed releases of this module. The work on the broker upload and the kept broker needs only the baseline, not the approval. It can start before the approval and ship in an earlier release, so that the work in the plugins does not wait for the review.
- **Proof:**
  - unit and property tests with a simulated clock, also under the race detector;
  - a fuzz test of random schedules against an independent judge written from the contract;
  - the test that the core imports the standard library only;
  - lint and format checks of this repository;
  - two reviewers who did not write the code try to break it: one reads it, one runs it.
- **Waits for:** the gate (phases 2 and 3). The broker upload and kept-broker work beside it waits for phase 2 only.

### Phase 5: adapters in the Proxmox VE and Ceph plugins

- **Result:** in each plugin, an adapter that maps every network call to a class and its resources, and pages that tell their backend which resources are visible. The Proxmox VE adapter covers the REST calls, the SSH sessions and the broker streams. The Ceph adapter covers the runner of remote commands, beside its existing limits, and the broker requests. The READMEs of both plugins describe the behaviour.
- **Proof:** the test that every network call has an entry in the table. The existing safety checks of both plugins keep their tests and pass unchanged. Attack review as in phase 4.
- **Waits for:** the release of phase 4. The plugins can take the upload and kept-broker release before it.

### Phase 6: measure again

- **Result:** the same scenarios as phase 2, on the changed code, with a report of before and after.
- **Proof:**
  - on the fast LAN, no page gets slower, within the limit of the contract;
  - on the slow link, actions of a person and health reads finish sooner;
  - on a link that changes during the run (good, bad, good), the state switches, does not flap, and recognises both a satellite-like link and a narrow quick link;
  - the CI of both plugins passes.
- **Waits for:** phase 5.

### Phase 7, later: SDK and IDE

Not started on purpose. It starts after the scheduler is proven in both plugins.

- **Result:**
  - the package and its wrappers move to the plugin SDK, mainly by a new import path;
  - the SDK offers network clients that are scheduled by default;
  - the host collects the visible resources of all tabs, panes and windows;
  - the host calculates a budget for each plugin and passes it down, as numbers only;
  - the host measures the real traffic of each plugin process and compares it with what its scheduler reports. A large difference shows a plugin that goes around its scheduler.
- **Proof:** to be defined in its own plan. The privacy rule of the contract holds: a plugin learns nothing about what other plugins show.
- **Waits for:** phase 6, and a decision of the maintainers to start it.

### Phase 8, later: marketplace check

- **Result:** the marketplace shows whether a plugin uses the shared scheduler. It starts with a visible warning that names the date from which the scheduler becomes required. From that date it is required for new versions built with an SDK version that contains it. Versions that are already published stay installable. Plugins without network traffic, or whose traffic is another program's, state it and get no warning.
- **Proof:** the check needs evidence of the package itself in the binary and a capability that the SDK registers when a scheduler is created. The list of Go modules is not proof, because every plugin will contain the SDK.
- **Waits for:** phase 7. The maintainers name the date when the SDK version with scheduled clients is released. This plan promises no date.

## 5. Before and after the approval

| Work | Before the approval and the baseline | After both |
| --- | --- | --- |
| Link simulation and page scenarios | Yes | Yes |
| Baseline of both plugins, unchanged code | Yes | Yes |
| Test fakes for views and budgets, in tests only | Yes | Yes |
| Broker upload and kept broker (work beside this plan) | After the baseline only | Yes |
| Contract and plan | Yes | Only by a new review |
| Scheduler core | No | Yes |
| Wrappers for HTTP, streams and SSH | No | Yes |
| Adapters in the Proxmox VE and Ceph plugins | No | Yes |
| Any optimization of traffic or page speed | No, not before the baseline | Yes |

## 6. Risks

| Risk | What reduces it |
| --- | --- |
| The scheduler slows a fast link. | The `Normal` state keeps today's parallelism and adds no waiting; phase 6 measures the fast LAN; the contract sets a limit. |
| An action waits for itself through nested calls. | Work under a held grant of the same group does not wait (contract, section 5); a test covers it. |
| A plugin call goes around the scheduler. | The table test fails for a call without an entry; later the host compares each process's traffic with its scheduler's report. |
| A library that the plugin uses opens its own connections. | The wrappers take any `http.RoundTripper`, `io.Reader`, `io.Writer` or `net.Conn`; the adapter review lists every client. |
| A safety check of a plugin gets weaker. | A change holds one grant from its first read to its send; the existing tests of the checks must pass unchanged. |
| The link state flaps. | In quickly, out slowly, with a gap between the thresholds; the changing-link scenario checks it. |
| A slow paced upload fails on its own time limits. | Contract, open decision 2. |
| Budgets leak what other plugins show. | A budget carries numbers only; phase 7 keeps this rule. |
| The gain is small. | The baseline shows where time goes before any code is written; a narrow call replaces a list only when the baseline shows a gain. |
| A scheduler change needs a release of this module. | Accepted until the package moves to the SDK. |
| The operating system offers no round-trip time for an open connection. | The time to first byte serves as an upper bound, and SSH keep-alives count; old samples keep the last known state. |

## 7. Open decisions

The contract lists them in [section 10](link-scheduler-contract.md#10-open-decisions), with the reasons.

| Decision | Proposal | Who decides |
| --- | --- | --- |
| A zero budget against a transfer that must end | A budget may pause `Bulk` and `Background`; a budget always ends; paused time does not count against the transfer's limits. | The reviewer, with this contract |
| Paced uploads and the upload's time limits | The wrapped writer reports the time it was held back, and the broker upload leaves that time out of its limits. | The reviewer, with this contract; the upload work adopts it |
| The floor for `Interactive` and `Health` | One place for both together, shared in turn; their bytes are never paced. | The reviewer, with this contract; the baseline can change it |
| Leaving joined work | The work goes on while a caller waits, is cancelled when the last leaves, and falls to the highest class still waiting. | The reviewer, with this contract |
| Naming the link between host and plugin | Decide in phase 7. | The maintainers, in phase 7 |
| The numbers marked for the baseline | The first proposals in the contract, section 9. | The baseline, in phase 2 |

## 8. What the reviewer is asked to approve

1. Every point that the contract marks **Decided**.
2. Every point that the contract marks **Proposed**, or a stated change of it.
3. An answer to each open decision of the contract, section 10.
4. The gates of this plan, section 3, and the order of its phases.

The reviewer is not asked to approve the numbers of the contract's section 9. The baseline sets them. The reviewer is not asked to approve phases 7 and 8, which get their own plans.
