// Package schedstream runs streams and transfers under a grant of the link scheduler
// (package linksched): it counts their bytes, paces Bulk work in chunks, and reports what the
// operating system measures of their connection. It holds no scheduling rule of its own. The
// HTTP and SSH wrappers (schedhttp, schedssh) are built on it.
//
// # For a plugin author
//
//	st, err := schedstream.Start(ctx, sched, linksched.Request{Class: linksched.ClassBulk, Group: cluster, Key: node})
//	if err != nil { return err }          // ErrLinkWait, ErrClosed, the error of ctx
//	defer st.Done()                       // every stream ends once; Done again is a no-op
//	w := st.Writer(conn)                  // or Reader, Inbound, Outbound, Conn
//	_, err = io.Copy(w, file)             // Bulk goes in chunks and gives way to higher work between two
//
// The broker upload of pkg/nodebroker takes the hook as it is:
//
//	cfg.UploadWriter = schedstream.UploadWriter(sched, linksched.Request{Group: cluster})
//
// # The grant
//
// A stream holds one grant from Start until Done. Its place is free earlier when the context of
// Start ends; the bytes that still pass then are counted and reported at Done. A wait for the pace
// that fails (the context, a deadline or a Close of a [Stream.Conn]) ends the stream, as the core
// asks of a wrapper; a later paced read or write fails with [linksched.ErrDone]. An [Upload] takes
// its place at its first Write and ends at Close, at a failed Write, or when its context ends.
// Under a context that holds a grant of the same group, Start does not wait: the stream runs under
// that grant (nested work of the contract).
//
// An error of the scheduler ([linksched.ErrClosed], [linksched.ErrDone] and the other refusals)
// reaches the caller bare only while no byte of the stream went or came. After that it comes as
// [ErrOutcomeUnknown], which [errors.Is] does not match with them: the target may have got the
// bytes, and the caller must not treat the work as not sent. [Started] makes the same of an error
// for a wrapper that knows more of what went.
//
// # Pace and chunks
//
// Only Bulk work is paced. Before each chunk of at most [linksched.Grant.ChunkSize] bytes the
// stream calls [linksched.Grant.Wait] and then moves exactly that chunk, so a transfer gives way
// to higher work within one chunk. A reader waits for a chunk and then reads at most that many
// bytes; a short read leaves the rest of the chunk booked. The time in Wait is [Stream.Held], and
// [Upload.Held] adds the wait for the first place: a limit of the caller that tells a stalled link
// from a held one leaves it out (open decision 2 of the contract). Budgets in bytes per second
// therefore act on Bulk only; on the other classes a budget acts through places.
//
// The bytes that the operating system holds unsent are bounded to [UnsentBytes] by [Bound]
// (TCP_NOTSENT_LOWAT, Linux and macOS), which [Stream.Socket] calls for Bulk. The bytes in flight
// stay unbounded, so a wide link keeps its speed. Over SSH the window of the channel adds up to
// its size on top; the connection below it is bounded where it is dialed (pkg/sshroute).
//
// # Samples
//
// A stream whose TCP socket is named with [Stream.Socket] reports, at most once a second and only
// after its own bytes went over the socket, the round trip that the system keeps for the socket
// (Linux: tcpi_rtt; macOS: tcpi_srtt of TCP_CONNECTION_INFO; Windows: none). On Linux it also
// reports the throughput of uploads: the bytes that the peer acknowledged, over the time that the
// delivery rate of the kernel gives for them, at least 64 KiB at a time, only after the slow start
// (1 MiB acknowledged, or six round trips), and only while the kernel does not mark the rate as
// limited by the sender's source. A source slower than the link therefore never makes the link
// look slow.
//
// An [Upload] that pkg/bootstrap carries learns the node's own count of arrived bytes
// ([Upload.Arrived]): that is the throughput of the broker upload on every system, without a
// socket.
//
// Only uploads measure the throughput. A download cannot tell a slow server from a slow link. So
// for groups that only download, and on macOS and Windows outside the broker upload, no
// throughput is measured: the places stay at the number of Normal, a paced transfer finds its
// rate by the time in which it comes back for its next chunk (the core does that), and the round
// trip alone decides the state.
//
// A read or write that fails with a broken connection ([Broken]) reports a lost connection, at
// most one per group and second (or round trip, when that is longer) from all wrappers together,
// so that one event that breaks many streams is one sample. A connection that does not cross the
// link (loopback, a Unix socket) gives no sample at all.
package schedstream
