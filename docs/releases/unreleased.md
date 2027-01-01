# Unreleased (for 0.4.1)

## A start on a fast link is as quick as before 0.4.0

0.4.0 sent the artifact as about 190 small frames, each read by the node with about six programs, and always as gzip that the node unpacks. On a fast link that took 2 to 3 seconds more than the one stream of 0.3.0 (Proxmox VE 2.2 s to 6.5 s, Ceph 1.2 s to 6.7 s).

- The upload is one stream again: the node reads exactly SIZE bytes with one `head -c`, and watches its file. Every 250 ms it says `SB1 PROGRESS` when the file grew, at most four lines a second, with the bytes that arrived on the node. The client never says that all bytes arrived before the node said so, and `VerifyTimeout` starts there.
- No reader has to be proven exact. The client sends nothing after the last byte until the node says `RUN`, so a `head` that reads ahead has nothing to take from the broker's input (tested with busybox, a head that reads ahead, a head that over-reads on purpose).
- The idle limit is that the file does not grow for `UploadIdleTimeout`, on the node after the first byte. The absolute limit is `UploadTimeout`, or the time that the upload takes at `MinLinkRate` when that is longer, so a link of 4 KiB/s and more ends. The node ends its reader on either limit, also when the client is gone; nothing stays. After the last byte the idle clock runs for the node's answers (it stood still in 0.4.0).
- Raw or gzip follows the round trip of the SSH connection, the smallest of three keepalive requests timed while the node is discovered: under 10 ms the artifact goes as it is (and is not compressed); otherwise gzip when it is smaller. A transport that cannot ping (new optional interface `bootstrap.Pinger`, implemented by the SSH transports) gets gzip as before. A wrong choice costs only bytes.
- The node needs no `timeout` any more, and needs a `sleep` that takes a fraction of a second (whole seconds are polled every second). A `head` that writes its output in blocks (the uutils-coreutils head writes 64 KiB at a time) shows a growing file in blocks, so a link under about 2 KiB/s may stall falsely there.
- On the test sandbox (lan, 5 starts each, median of the broker start): Ceph 1.22 s (0.3.x) and 1.34 s now; Proxmox VE 1.53 s and 1.53 s. Over the 800 ms, 0.9 Mbit/s link the start is not slower than 0.4.0 (gzip, 6.4 MB).
- Removed: the frames, the signs of life, the reader proof, the stream fallback and their tests.

## A broker that ends before it answers ends the start, with its cause

- The deployment script writes `SB1 EXIT <token> <status>` to stderr when the broker process ends. The client takes that line out of the retained stderr. If the SSH server keeps the channel open after the process ended (a test server whose command waits for the client's end of input does), the session is closed one second later, so a start no longer waits for its deadline.
- New `(*bootstrap.Connection).ExitFailure(wait)` returns a `*bootstrap.Failure` of the new kind `FailBrokerExited` with `ExitStatus` (128 plus the signal for a kill) and `StderrTail`, the last lines of the broker's stderr cleaned of control characters and escape sequences and bounded. A failed handshake in `nodebroker` now says how the broker ended instead of the end of the stream.
- The last words are only what the broker wrote itself: the script writes `SB1 BROKER <token>` just before it starts the broker, and nothing before it (a profile or a banner of the node) is in `StderrTail`. The message says the exit status and that the last words are in the log; the text is in `StderrTail` and in the log of `nodebroker`, not in the words for a person or a tool result.
- With a real sshd (Alpine/busybox and Debian), exit 0, exit 1 with stderr text and a kill end the start in about 0.4 s, kept or not.

## Kept broker calls

- `bootstrap.CheckKept` and `bootstrap.RemoveKept` return when their context ends, also when the node hangs: the session is closed.
- `nodebroker.RemoveKept` says that the removal went through and only the check afterwards failed, as a value: `Kept.Removed` is true and the error is of the new `ClassKeptUnchecked`.
- `nodebroker.Kept.OwnReference` says that this installation has a reference on the node.

All additions only (the new `Pinger` among them); `apidiff` reports no incompatible change in `pkg/bootstrap` and `pkg/nodebroker`.
