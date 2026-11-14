# Performance methodology

Actual measurements, not estimated improvements, determine acceptance. Record hardware, OS/kernel, Go toolchain, command, workload and raw output under `docs/evidence`. Keep fixture serialization separate from live kernel collection and SSH costs.

Benchmarks cover framing, Protobuf encoding/decoding, round trips, procfs parsing/scanning, socket enumeration, full-record delta generation, fanout, and bounded history append/replay. Typed fixture tables contain 100, 1000 and 10000 process records. Such fixtures measure serialization and algorithms, not real process enumeration.

Run correctness with the race detector. Run performance without it using `GOWORK=off go test ... -run '^$' -bench . -benchmem -count=1`. Capture startup, handshake, upload and SSH bootstrap separately. Native benchmarks must run on their target OS. Slow-consumer and high-churn scenarios must preserve explicit loss semantics.

Idle measurements must identify sampling duration and process scope. CPU targets use one logical core as 100%. CPU counters are cumulative nanoseconds; rates use monotonic elapsed time, never wall-clock subtraction. Memory metrics use bytes. The directive's targets remain aspirational until measured: idle CPU under 0.5%, idle RSS under 20 MiB, ordinary monitoring under 40 MiB, and a 1000-process scan under 100 ms on representative hardware. Report misses rather than weaken the workload.

Full-record deltas are the initial choice. Compare their encoding and reconstruction costs with changed-field payloads before adding a more complex public delta contract. Include shared source snapshots, subscriber queues, journal retention, native buffers and protocol windows when accounting for bounded memory.

Golden golangci-lint performance rules protect obvious allocation and conversion mistakes. They do not replace runtime profiles or justify speculative optimization.
