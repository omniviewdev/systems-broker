# Unreleased (for 0.4.1)

## A broker that ends before it answers ends the start, with its cause

- The deployment script writes `SB1 EXIT <token> <status>` to stderr when the broker process ends. The client takes that line out of the retained stderr. If the SSH server keeps the channel open after the process ended (a test server whose command waits for the client's end of input does), the session is closed one second later, so a start no longer waits for its deadline.
- New `(*bootstrap.Connection).ExitFailure(wait)` returns a `*bootstrap.Failure` of the new kind `FailBrokerExited` with `ExitStatus` (128 plus the signal for a kill) and `StderrTail`, the last lines of stderr cleaned of control characters and escape sequences and bounded. A failed handshake in `nodebroker` now says how the broker ended instead of the end of the stream.
- With a real sshd (Alpine/busybox and Debian), exit 0, exit 1 with stderr text and a kill end the start in about 0.4 s, kept or not.

## Kept broker calls

- `bootstrap.CheckKept` and `bootstrap.RemoveKept` return when their context ends, also when the node hangs: the session is closed.
- `nodebroker.RemoveKept` says that the removal went through and only the check afterwards failed, as a value: `Kept.Removed` is true and the error is of the new `ClassKeptUnchecked`.
- `nodebroker.Kept.OwnReference` says that this installation has a reference on the node.

All additions only; `apidiff` reports no incompatible change in `pkg/bootstrap` and `pkg/nodebroker`.
