# Unreleased

## The Windows process list is read while processes start

- The process list and the connection tables of Windows are read into a buffer of the size that the system says. When a process, a thread or a connection started between the two reads, the table was larger again, and after four tries the caller got `RESOURCE_EXHAUSTED` ("changed during four bounded reads") instead of a list. The buffer now has a reserve above the size that the system says: a quarter of it, at least 64 KiB, never above the limit of 32 MiB; a table that fits the limit exactly is still read. The number of tries stays four. The Windows connection table is cut to the bytes that the system wrote.
- The process table of macOS (`sysctl`) has the same reserve. All three reads use one retry loop. When the system says no larger size, the buffer doubles, at most to the limit. A process table that the system reports as read with no bytes is an internal error, not an empty list.

## A cancelled connection is reported as cancelled

- **A caller that was cancelled gets the cancel.** When a caller cancelled while the connection to a node failed at the same moment, the failure could reach that caller instead of the cancel, and could be kept as the node's failure for the next caller. The caller that cancelled now always gets the cancel, and a connection attempt that every caller left keeps no failure.

## Plugins can schedule their work on a slow link

- **The link scheduler.** `pkg/linksched` decides, for each group of work on one link (a cluster behind one line), what runs now. Actions and page loads go before bulk transfers, and bulk transfers are paced to what the link carries, so a long upload no longer holds back every click. On a fast link nothing waits. The scheduler learns the link from the traffic that runs anyway: round trips, delivered bytes and lost connections. It starts no probes of its own.
- **Wrappers for the connections of a plugin.** `schedhttp` wraps the transport of an HTTP API client, `schedstream` a stream or an upload, and `schedssh` a remote command. `sshaccess` and `bootstrap` report what the link does. A plugin adds a class to each call (`linksched.WithRequest`); the rest is in the package docs.
- **Errors say whether anything was sent.** `ErrLinkWait`, `ErrClosed` and `ErrInvalidRequest` come bare only when no byte of the work left, so the caller may send again. After the first byte (request headers count) they come as `schedstream.ErrOutcomeUnknown`: the work may have arrived and must not be repeated as if it had not. A cancel or deadline of the caller stays a context error.
- **Measured** on an emulated link of 800 ms and 0.9 Mbit/s with a 512 KB buffer:
  - The scheduler sees a slow link 5.7 s after a direct connect, 18.6 s through a jump host.
  - Three nodes while a 6.4 MB upload runs: actions take 3.2 s instead of 13.9 s (median), reads 3.3 s instead of 13.9 s. The upload takes 83.7 s instead of 79.4 s.
  - A connection that dies under four commands is one lost connection, not four.
  - When the link becomes 100 times faster, 1 MB uploads take 0.28 s within 40 s and 0.12 s, as without the scheduler, after about 100 s; the slow mode ends 95 s after the change.
- **Costs.**
  - An upload alone takes 72.7 s instead of 66.7 s.
  - An upload beside many small reads took 63 s instead of 46 s.
  - A link that flips between slow and fast every 20 s stays in slow mode: in 3 minutes, 300 uploads of 1 MB instead of 639, and 0.2 s instead of 0.12 s each in the fast phases. In the slow phases actions and pages are faster with the scheduler (pages 1.3–7.1 s instead of 4.3–12.1 s).
