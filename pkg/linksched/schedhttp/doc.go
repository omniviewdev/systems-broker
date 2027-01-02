// Package schedhttp is an [net/http.RoundTripper] that runs each request under a grant of the
// link scheduler (package linksched). It holds no scheduling rule of its own.
//
// # For a plugin author
//
//	rt := schedhttp.New(sched, transport, schedhttp.Options{Default: linksched.Request{Group: cluster, Key: "api"}})
//	client := &http.Client{Transport: rt}                    // the transport and its pool stay as they are
//	ctx = linksched.WithRequest(ctx, linksched.Request{Class: linksched.ClassView, Resources: res})
//	resp, err := client.Do(req.WithContext(ctx))             // waits for a place; ErrLinkWait through *url.Error
//	defer resp.Body.Close()                                  // the place is held until the end of the body or Close
//
// # Class and group
//
// The request comes from the context ([linksched.WithRequest]); the group, key and class that it
// lacks come from [Options.Default], and a missing class is Background. With [Options.Strict] a
// missing class is an error that matches [linksched.ErrInvalidRequest]: the tests of an adapter
// set it, so that a call missing from the adapter's table fails. In production
// [Options.NoClass] is told once per transport, so that a forgotten class, which lowers an action
// silently, is found.
//
// # The grant
//
//   - It is taken before the request goes to the wrapped transport and held until the response
//     body is read to its end, fails or is closed. An error before the headers ends it at once.
//     A response without a body (HEAD, 204, 304) ends it with the headers.
//   - A body that lies unread for [Options.IdleBody] (30 s; no Read in progress) while other work
//     of its group waits gives its place back and goes on without one, as a long stream does: a
//     later Read works as before, unpaced, and its bytes are not counted. [Options.BodyIdle] is
//     told. This is the bound of a body that was dropped without Close: the garbage collector may
//     never run in an idle process (Go's periodic collection begins only after a first one), so
//     the collection, which ends the grant and tells [Options.BodyNotClosed], comes late or not
//     at all. With a RunTimeout the end of the grant would end the body, so there the time limit
//     is the bound. A body nested in an action holds no place of its own. Close every body.
//   - A held body holds its place. A caller that keeps a body open and makes another call of the
//     same group under a context that carries no grant waits for a second place: on a group with
//     one place it waits for itself until the open body gives its place back (IdleBody, when it is
//     not being read), or until MaxWait ([linksched.ErrLinkWait]) or its context ends, whichever
//     comes first. The scheduler cannot see that the two calls belong together.
//     Read the body to its end or close it first, or make both calls under a context that holds a
//     grant (an action, or [linksched.Do]), where the second one nests and does not wait.
//   - Each hop of a redirect is a request of its own; [net/http.Client] closes the body of one hop
//     before it sends the next, so one place is enough. A retry inside the wrapped transport stays
//     within the grant of its request. A body that the transport sends again (GetBody) is counted
//     again: the link carried it twice.
//   - A 101 Switching Protocols answer, and a request marked with [WithLongStream], end the grant
//     with the headers: a terminal or an event stream holds no place while it stays open, and its
//     bytes are not counted. A marked request runs under the caller's context, so the end of the
//     grant does not cut it. The body of a 101 stays the [io.ReadWriteCloser] of the transport.
//   - Work started under the context of the request nests in its grant; a call under a context
//     that already holds a grant of the same group (an action, or work joined with [linksched.Do])
//     runs under that grant and does not wait.
//   - The request body is always closed, also when the wait for the place fails.
//
// Bodies are counted both ways. Bulk bodies are paced in chunks (package schedstream).
//
// # Samples
//
// Through [net/http/httptrace], composed with a trace that the caller put into the context:
//
//   - the TCP handshake of a new connection as a round trip;
//   - the TLS handshake as a time to first byte, an upper bound only;
//   - the round trip that the operating system keeps for the connection (Linux, macOS), read once
//     bytes of the request went over it, so a pooled connection that was idle gives no old value;
//   - where the system keeps none, the time from the connection to the first byte of the answer,
//     an upper bound only, at most four times a second per transport;
//   - a connection that breaks after the request got it, as a lost connection: at most one per
//     group and second (or round trip, when longer), so that one reset of many requests is one
//     sample;
//   - for a Bulk request with a body, the throughput of its socket after its slow start (see
//     schedstream).
//
// A connection that does not cross the link (loopback, as a local proxy or an ssh -L forward, or
// a Unix socket) gives no sample at all. A connection to a proxy gives no round trip: it would be
// that of the first hop. The transport knows a proxy only when it wraps an [net/http.Transport]
// with a Proxy, asked once per request. A dialer of the plugin that wraps connections exposes the
// connection below with a method NetConn() [net.Conn], as [crypto/tls.Conn] does, else no round
// trip of the system is read. A custom DialTLSContext gives no TLS events; a dialer that uses
// [net.Dialer] with the context that it is given still gives the TCP handshake.
//
// # Cost on a fast link
//
// One Acquire and Done of the scheduler, a trace of six hooks, one wrapper of the body and one
// read of the socket per request: a few allocations and no round trip. The transport's pool, its
// connections and HTTP/2 stay as they are.
//
// # For the adapters of the plugins
//
//   - The plugins keep their own limits: Proxmox VE its slots (4 background, 2 lists, 64 actions,
//     and the dial limit of 16), Ceph its sessions per node (4), its tool lane and its bulk and
//     process lanes. The scheduler's place is taken after them, directly before the request or
//     the session: a call never holds a place while it waits for a lane of the plugin.
//   - The places of a group in Normal are the sum that these limits allow, or the scheduler lowers
//     a fast link: Proxmox VE 4 + 2 + 64 = 70 for the API, plus the broker upload (nodebroker
//     MaxUploads, 1 by default), plus the live reads that the broker clients run at once; Ceph 4
//     for each node in use, plus the upload.
//   - [linksched.ErrLinkWait], [linksched.ErrClosed] and [linksched.ErrInvalidRequest], bare, mean
//     that nothing was sent: they come only before the request left. An adapter maps them to the
//     plugin's own error for that (Proxmox VE: notSentError), so that a write that waited too long
//     in the queue is not an answer that got lost. An error of the scheduler after the headers
//     went (a Close, or the end of a grant, while the body is paced or read) comes as
//     [schedstream.ErrOutcomeUnknown], which matches none of them: the request may have arrived,
//     and a write must not be repeated as if it had not.
//   - A time limit of the plugin that counts from the start of the call (Proxmox VE: 30 s) becomes
//     RunTimeout of the request, so that the wait in the queue does not use it up.
//   - Proxmox VE's idleConn offers NetConn() [net.Conn], else the round trip of its sockets is not
//     read.
//
// # One group for API and SSH
//
// The API and the SSH connections of one cluster go over the same link: they are one group, and
// the node (or "api") is the key:
//
//	group := linksched.Group("cluster/" + id)
//	api := schedhttp.New(sched, pool, schedhttp.Options{Default: linksched.Request{Group: group, Key: "api"}})
//	_ = schedssh.Run(ctx, sched, linksched.Request{Class: linksched.ClassView, Group: group, Key: linksched.Key(node)},
//		lease.Ended(), lost(lease), runCommand)
//	brokers.UploadWriter = schedstream.UploadWriter(sched, linksched.Request{Group: group})
//	access.Samples = func(node string, s sshaccess.LinkSample) { sched.Observe(group, sample(s)) }
package schedhttp
