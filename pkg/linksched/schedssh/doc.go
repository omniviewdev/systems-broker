// Package schedssh runs remote commands under a grant of the link scheduler (package linksched)
// and turns what the SSH layer measures anyway into samples. It needs no particular SSH library:
// a command is a function that opens its own session, and a keep-alive needs only SendRequest.
// It holds no scheduling rule of its own.
//
// # For a plugin author
//
//	lost := func() error { if err := lease.Err(); !errors.Is(err, sshaccess.ErrClosed) { return err }; return nil }
//	err := schedssh.Run(ctx, sched, linksched.Request{Class: linksched.ClassView, Group: cluster, Key: node},
//		lease.Ended(), lost, func(st *schedstream.Stream) error {
//			s, err := sshshell.Start(st.Context(), lease.Client(), &sshshell.Options{Stdin: st.Outbound(stdin), Output: st.Inbound(out)})
//			...                                   // wait for the command as today
//		})
//
// The place is taken after the plugin's own limits (its sessions per node, its tool and bulk
// lanes), directly before the session opens: a command never holds a place while it waits for
// a lane of the plugin. Those limits stay; the places of the group are the sum that they allow.
//
// # Samples
//
// The samples of SSH come from pkg/sshaccess: its Config.Samples reports, per node, the TCP
// connect of a direct dial, the round trip of its socket about once a second while it moves bytes
// (this is what shows the queue that an upload builds), the answer time of each keepalive (every
// 15 seconds, when a lease finds the connection quiet, and once at once after a dial through a
// jump host), and a lost connection that the manager did not close itself. The adapter passes
// them on:
//
//	cfg.Samples = func(node string, s sshaccess.LinkSample) {
//		switch s.Kind {
//		case sshaccess.SampleConnect, sshaccess.SampleSocket, sshaccess.SampleKeepalive:
//			schedssh.RoundTrip(sched, cluster, s.Time)
//		case sshaccess.SampleLost:
//			schedssh.Lost(sched, cluster)
//		}
//	}
//
// The throughput of the broker upload comes from the node's own count of arrived bytes (see
// schedstream.Upload.Arrived). Without these, a group that only uses SSH stays Unknown.
//
// A keep-alive that the plugin sends itself goes through [KeepAlive], with a time limit: an answer
// is a round trip, no answer in time is no sample (a slow link is not a lost one), and a failure
// is a lost connection only when the cause says so. Over a loopback address (a forward, a local
// proxy) nothing is a sample.
//
// # The grant
//
// [Run] holds one grant while fn runs: a remote command cannot be interrupted, so it is admitted
// and not interrupted. The grant ends when fn returns, or at once when the connection ends
// (ended is closed) while fn still runs. That end is a lost connection only when the cause says
// so and ctx has not ended: a close by the plugin, a cancel or a page that leaves is none. One end
// of a connection under many commands is one sample. A command that hangs without an end of its
// connection holds its place until fn returns: the scheduler reports a grant held long, and the
// plugin's own time limit of the command (RunTimeout, or the limit it has today) ends it. A cancel
// of ctx frees the place at once; the remote process may run on until the plugin's interrupt ends
// it, so for that moment the node runs more than the places.
//
// Interactive shells and other streams that stay open are not run with Run: they would hold a
// place for hours.
package schedssh
