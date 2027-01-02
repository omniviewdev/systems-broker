# Unreleased

## The Windows process list is read while processes start

- The process list and the connection tables of Windows are read into a buffer of the size that the system says. When a process, a thread or a connection started between the two reads, the table was larger again, and after four tries the caller got `RESOURCE_EXHAUSTED` ("changed during four bounded reads") instead of a list. The buffer now has a reserve above the size that the system says: a quarter of it, at least 64 KiB, never above the limit of 32 MiB; a table that fits the limit exactly is still read. The number of tries stays four. The Windows connection table is cut to the bytes that the system wrote.
- The process table of macOS (`sysctl`) has the same reserve. All three reads use one retry loop. When the system says no larger size, the buffer doubles, at most to the limit. A process table that the system reports as read with no bytes is an internal error, not an empty list.

## A cancelled connection is reported as cancelled, and a killed start is cleaned up

- **A caller that was cancelled gets the cancel.** When a caller cancelled while the connection to a node failed at the same moment, the failure could reach that caller instead of the cancel, and could be kept as the node's failure for the next caller. The caller that cancelled now always gets the cancel, and a connection attempt that every caller left keeps no failure.
- **A directory that a killed start left on the node is removed.** If the supervisor on the node was killed (`SIGKILL`) just after it started the broker, and before it noted the broker's process id, its directory was never removed by any later start, because it could belong to a running broker. Where the SSH server closes the input of a session when the session ends (OpenSSH does; this is not proven for every server), a broker whose supervisor is gone ends with it, so the next start now removes such a directory when its marker is more than an hour old. A younger one is left, as before, and so is one whose supervisor still runs, whose marker is a link, or when the node's `find` cannot tell the age (it has no `-mmin`).
