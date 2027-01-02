# Unreleased

## Two faults of a start that was cut short

- **A shell that was cancelled gets the cancel.** When the caller cancelled while the dial to a node failed at the same moment, the failure could reach the caller instead of the cancel, and be kept as the node's failure for the next caller. The caller that cancelled now always gets the cancel, and a dial whose every caller was cancelled keeps no failure.
- **A session directory that a killed supervisor left is removed.** If the supervisor on the node was killed (`SIGKILL`) just after it started the broker and before it noted the broker's process id, its directory was never removed by any later start, because the directory could belong to a running broker. A directory in that state whose marker is more than an hour old is now removed by the next start (a broker whose supervisor is gone ends with its input long before). A younger one is left, as before.
