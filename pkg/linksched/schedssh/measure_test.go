//go:build linkmeasure

// The measurements of the SSH samples on a slow link. They run only in a network namespace whose
// loopback device carries the link; testdata/linkmeasure.sh makes it and runs them (see
// testdata/README.md).
//
// Every packet crosses lo once, so a round trip is 800 ms and all traffic shares 0.9 Mbit/s. The
// node listens on 10.99.0.1, the jump host on 10.99.0.2: through the jump the path is two such
// links.
package schedssh_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/internal/linkgate"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedssh"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedstream"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

const mgroup linksched.Group = "cluster"

func needLink(t *testing.T) {
	t.Helper()
	if os.Getenv("LINKMEASURE") != "1" {
		t.Skip("runs only in the namespace of the link (see the file comment)")
	}
}

// ---- the node and the jump host ----

type mnode struct {
	ln   net.Listener
	cfg  *ssh.ServerConfig
	host ssh.Signer
	sunk atomic.Int64 // bytes that the command "sink" received: the size of the node's file
	mu   sync.Mutex
	raw  []net.Conn
}

func startNode(t *testing.T, addr string, client ssh.PublicKey) *mnode {
	t.Helper()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	host, _ := ssh.NewSignerFromKey(key)
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if bytes.Equal(k.Marshal(), client.Marshal()) {
			return &ssh.Permissions{}, nil
		}
		return nil, errors.New("unknown key")
	}}
	cfg.AddHostKey(host)
	ln, err := net.Listen("tcp", addr+":0")
	if err != nil {
		t.Fatal(err)
	}
	n := &mnode{ln: ln, cfg: cfg, host: host}
	t.Cleanup(func() { _ = ln.Close(); n.cut() })
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			n.mu.Lock()
			n.raw = append(n.raw, c)
			n.mu.Unlock()
			go n.serve(c)
		}
	}()
	return n
}

func (n *mnode) port() uint16 {
	return uint16(n.ln.Addr().(*net.TCPAddr).Port)
}

// cut resets every connection of the node, as a link that dies.
func (n *mnode) cut() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, c := range n.raw {
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetLinger(0)
		}
		_ = c.Close()
	}
	n.raw = nil
}

type countW struct{ n *atomic.Int64 }

func (c countW) Write(p []byte) (int, error) { c.n.Add(int64(len(p))); return len(p), nil }

func (n *mnode) serve(c net.Conn) {
	_, chans, reqs, err := ssh.NewServerConn(c, n.cfg)
	if err != nil {
		return
	}
	go func() {
		for r := range reqs {
			if r.WantReply {
				_ = r.Reply(r.Type == "keepalive@openssh.com", nil)
			}
		}
	}()
	for nc := range chans {
		switch nc.ChannelType() {
		case "session":
			go n.session(nc)
		case "direct-tcpip":
			go forward(nc)
		default:
			_ = nc.Reject(ssh.UnknownChannelType, "no")
		}
	}
}

func (n *mnode) session(nc ssh.NewChannel) {
	ch, reqs, err := nc.Accept()
	if err != nil {
		return
	}
	defer ch.Close()
	for r := range reqs {
		if r.Type != "exec" {
			_ = r.Reply(false, nil)
			continue
		}
		_ = r.Reply(true, nil)
		switch string(r.Payload[4:]) {
		case "sink":
			_, _ = io.Copy(countW{&n.sunk}, ch)
		case "echo":
			_, _ = io.WriteString(ch, "ok\n")
		case "read": // a small read of a page: 20 KB of output
			_, _ = ch.Write(make([]byte, 20<<10))
		default: // hang
			_, _ = io.Copy(io.Discard, ch)
		}
		var st [4]byte
		binary.BigEndian.PutUint32(st[:], 0)
		_, _ = ch.SendRequest("exit-status", false, st[:])
		return
	}
}

func forward(nc ssh.NewChannel) {
	var p struct {
		Host  string
		Port  uint32
		OHost string
		OPort uint32
	}
	if err := ssh.Unmarshal(nc.ExtraData(), &p); err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, "bad")
		return
	}
	t, err := net.Dial("tcp", net.JoinHostPort(p.Host, strconv.Itoa(int(p.Port))))
	if err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	ch, reqs, err := nc.Accept()
	if err != nil {
		_ = t.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	go func() { _, _ = io.Copy(t, ch); _ = t.Close() }()
	_, _ = io.Copy(ch, t)
	_ = ch.Close()
}

// ---- the plugin side: an sshaccess manager whose samples go to a scheduler ----

type emptyResolver struct{}

func (emptyResolver) Directory(context.Context) (sshaccess.Directory, error) {
	return sshaccess.Directory{}, nil
}

// sampleLog records what reaches the scheduler, in seconds from its start.
type sampleLog struct {
	t0 time.Time
	mu sync.Mutex
	l  []string
	n  map[linksched.SampleKind]int
}

func tap(t *testing.T) *sampleLog {
	t.Helper()
	sl := &sampleLog{t0: time.Now(), n: make(map[linksched.SampleKind]int)}
	f := func(_ linksched.Group, smp linksched.Sample) {
		sl.mu.Lock()
		defer sl.mu.Unlock()
		sl.n[smp.Kind]++
		kind := map[linksched.SampleKind]string{
			linksched.SampleRoundTrip: "rtt", linksched.SampleFirstByte: "firstbyte",
			linksched.SampleTransfer: "transfer", linksched.SampleConnectionLost: "lost",
		}[smp.Kind]
		rate := ""
		if smp.Kind == linksched.SampleTransfer {
			rate = fmt.Sprintf(" %.0f kbit/s", float64(smp.Bytes)*8/smp.Time.Seconds()/1000)
		}
		sl.l = append(
			sl.l,
			fmt.Sprintf("%6.2fs %s %v%s", time.Since(sl.t0).Seconds(), kind, smp.Time.Round(time.Millisecond), rate),
		)
	}
	linkgate.Tap.Store(&f)
	t.Cleanup(func() { linkgate.Tap.Store(nil) })
	return sl
}

func (sl *sampleLog) dump(t *testing.T) {
	t.Helper()
	sl.mu.Lock()
	defer sl.mu.Unlock()
	for _, l := range sl.l {
		t.Log("  sample", l)
	}
}

type env struct {
	s     *linksched.Scheduler
	m     *sshaccess.Manager
	node  *mnode            // "direct", 10.99.0.1
	nodes map[string]*mnode // "direct", "b" (10.99.0.3), "c" (10.99.0.4)
	sl    *sampleLog
	lostN atomic.Int32 // SampleLost of sshaccess
}

func newEnv(t *testing.T, places int) *env {
	t.Helper()
	needLink(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { // sshauth refuses trust files in a directory others can write
		t.Fatal(err)
	}
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(key)
	block, _ := ssh.MarshalPrivateKey(key, "")
	keyPath := filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	node := startNode(t, "10.99.0.1", signer.PublicKey())
	jump := startNode(t, "10.99.0.2", signer.PublicKey())
	nb := startNode(t, "10.99.0.3", signer.PublicKey())
	nc := startNode(t, "10.99.0.4", signer.PublicKey())
	kh := knownhosts.Line([]string{knownhosts.Normalize(node.ln.Addr().String())}, node.host.PublicKey()) + "\n" +
		knownhosts.Line([]string{knownhosts.Normalize(jump.ln.Addr().String())}, jump.host.PublicKey()) + "\n" +
		knownhosts.Line([]string{knownhosts.Normalize(nb.ln.Addr().String())}, nb.host.PublicKey()) + "\n" +
		knownhosts.Line([]string{knownhosts.Normalize(nc.ln.Addr().String())}, nc.host.PublicKey()) + "\n"
	khPath := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(khPath, []byte(kh), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return places }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	e := &env{s: s, node: node, sl: tap(t), nodes: map[string]*mnode{"direct": node, "b": nb, "c": nc}}
	sec := &sshsection.Section{
		User: "u", Agent: new(false), IdentityFiles: []string{keyPath}, KnownHostsFiles: []string{khPath},
		Nodes: map[string]sshsection.Node{
			"direct": {Address: "10.99.0.1", Port: node.port()},
			"jumped": {
				Address: "10.99.0.1",
				Port:    node.port(),
				Jump:    []string{"u@10.99.0.2:" + strconv.Itoa(int(jump.port()))},
			},
			"b": {Address: "10.99.0.3", Port: nb.port()},
			"c": {Address: "10.99.0.4", Port: nc.port()},
		},
	}
	// The mapping of the adapter, as the doc of schedssh shows it.
	samples := func(_ string, smp sshaccess.LinkSample) {
		switch smp.Kind {
		case sshaccess.SampleConnect, sshaccess.SampleSocket, sshaccess.SampleKeepalive:
			schedssh.RoundTrip(s, mgroup, smp.Time)
		case sshaccess.SampleLost:
			e.lostN.Add(1)
			schedssh.Lost(s, mgroup)
		}
	}
	e.m, err = sshaccess.NewManager(&sshaccess.Config{
		Section: sec, Resolver: emptyResolver{}, Samples: samples,
		Texts: sshaccess.Texts{ConfigFile: "clusters.yaml", Compare: "the console", Approve: "Approve it."},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.m.Close)
	return e
}

func (e *env) lease(t *testing.T, node string) *sshaccess.Lease {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	l, err := e.m.Acquire(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Release)
	return l
}

func lossOf(l *sshaccess.Lease) func() error {
	return func() error {
		if err := l.Err(); !errors.Is(err, sshaccess.ErrClosed) {
			return err
		}
		return nil
	}
}

// echo runs one short command as an action and returns its time, the wait for a place included.
func (e *env) echo(l *sshaccess.Lease) (time.Duration, error) {
	st := time.Now()
	err := schedssh.Run(context.Background(), e.s,
		linksched.Request{Class: linksched.ClassInteractive, Group: mgroup, Key: "direct"}, l.Ended(), lossOf(l),
		func(*schedstream.Stream) error {
			sess, err := l.Client().NewSession()
			if err != nil {
				return err
			}
			defer sess.Close()
			_, err = sess.Output("echo")
			return err
		})
	return time.Since(st), err
}

// ---- the measurements ----

// TestMeasureSecondsToConstrained: from the first Acquire of a node to the group's Constrained,
// with the samples of sshaccess only, direct and through a jump host.
//
//nolint:paralleltest // a measurement needs the link alone
func TestMeasureSecondsToConstrained(t *testing.T) {
	for _, node := range []string{"direct", "jumped"} {
		t.Run(node, func(t *testing.T) {
			e := newEnv(t, 5)
			t0 := time.Now()
			e.lease(t, node)
			dial := time.Since(t0)
			for e.s.State(mgroup).Link != linksched.StateConstrained && time.Since(t0) < 45*time.Second {
				time.Sleep(20 * time.Millisecond)
			}
			st := e.s.State(mgroup)
			t.Logf(
				"RESULT %s: dial %.2fs, state %v after %.2fs",
				node,
				dial.Seconds(),
				st.Link,
				time.Since(t0).Seconds(),
			)
			e.sl.dump(t)
		})
	}
}

// TestMeasureBacklogDuringAnUpload: the time of an action on the same connection as a broker upload
// of 1.5 MB, before and during the upload, and the rate samples of the upload.
//
//nolint:paralleltest // a measurement needs the link alone
func TestMeasureBacklogDuringAnUpload(t *testing.T) {
	e := newEnv(t, 5)
	l := e.lease(t, "direct")
	for i := range 3 {
		d, err := e.echo(l)
		t.Logf("RESULT action before the upload %d: %.2fs %v", i, d.Seconds(), err)
	}
	sess, err := l.Client().NewSession()
	if err != nil {
		t.Fatal(err)
	}
	in, _ := sess.StdinPipe()
	if err = sess.Start("sink"); err != nil {
		t.Fatal(err)
	}
	const size = 1500 << 10
	up := schedstream.NewUpload(context.Background(), e.s, linksched.Request{Group: mgroup, Key: "direct"}, in)
	t0 := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(up, bytes.NewReader(make([]byte, size)))
		_ = up.Close()
		_ = in.Close()
		_ = sess.Wait()
	}()
	go func() { // the node's count of arrived bytes, as pkg/bootstrap reads it
		for {
			select {
			case <-done:
				return
			case <-time.After(250 * time.Millisecond):
				up.Arrived(e.node.sunk.Load())
			}
		}
	}()
	for open := true; open; {
		select {
		case <-done:
			open = false
		case <-time.After(2 * time.Second):
			at := time.Since(t0)
			d, aerr := e.echo(l)
			t.Logf(
				"RESULT action at %5.1fs of the upload: %.2fs %v (arrived %d KiB)",
				at.Seconds(),
				d.Seconds(),
				aerr,
				e.node.sunk.Load()>>10,
			)
		}
	}
	took := time.Since(t0)
	t.Logf("RESULT upload of %d KiB: %.1fs, %.0f kbit/s, held %.1fs, state %v", size>>10, took.Seconds(),
		float64(size)*8/took.Seconds()/1000, up.Held().Seconds(), e.s.State(mgroup).Link)
	e.sl.dump(t)
}

// TestMeasureBurstOfLosses: four commands and the manager see one connection die; the samples of
// lost connections that reach the scheduler.
//
//nolint:paralleltest // a measurement needs the link alone
func TestMeasureBurstOfLosses(t *testing.T) {
	e := newEnv(t, 8)
	l := e.lease(t, "direct")
	var wg sync.WaitGroup
	started := make(chan struct{}, 4)
	for range 4 {
		wg.Go(func() {
			_ = schedssh.Run(context.Background(), e.s,
				linksched.Request{Class: linksched.ClassView, Group: mgroup, Key: "direct"}, l.Ended(), lossOf(l),
				func(*schedstream.Stream) error {
					sess, err := l.Client().NewSession()
					if err != nil {
						started <- struct{}{}
						return err
					}
					defer sess.Close()
					in, _ := sess.StdinPipe()
					defer in.Close()
					if err = sess.Start("hang"); err != nil {
						started <- struct{}{}
						return err
					}
					started <- struct{}{}
					return sess.Wait()
				})
		})
	}
	for range 4 {
		<-started
	}
	time.Sleep(1500 * time.Millisecond) // past the gate of any earlier loss
	e.sl.mu.Lock()
	before := e.sl.n[linksched.SampleConnectionLost]
	e.sl.mu.Unlock()
	e.node.cut()
	select {
	case <-l.Ended():
	case <-time.After(time.Minute):
		t.Fatal("the connection did not end")
	}
	wg.Wait()
	time.Sleep(3 * time.Second)
	e.sl.mu.Lock()
	lost := e.sl.n[linksched.SampleConnectionLost] - before
	e.sl.mu.Unlock()
	t.Logf(
		"RESULT one dead connection under 4 commands: %d lost samples reached the scheduler (sshaccess reported %d), state %v",
		lost,
		e.lostN.Load(),
		e.s.State(mgroup).Link,
	)
	e.sl.dump(t)
}

// setRate asks the watcher of testdata/linkmeasure.sh to change the rate of the link.
func setRate(t *testing.T, rate string) {
	t.Helper()
	if err := os.WriteFile("/tmp/rate", []byte(rate), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 50 { // the watcher takes the file away when the rate holds
		if _, err := os.Stat("/tmp/rate"); errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("no watcher changed the rate: run through testdata/linkmeasure.sh")
}

// TestMeasureFasterLink: a paced upload on a link that is faster than the scheduler's estimate:
// the samples that it gives in 60 s, and whether and how fast its rate rises. "estimate" starts
// with an estimate of 1 Mbit/s on a link of 5 Mbit/s; "switch" starts on 0.9 Mbit/s, and the link
// goes to 5 Mbit/s after 20 s.
//
//nolint:paralleltest,gocognit // a measurement needs the link alone, and reads from top to bottom
func TestMeasureFasterLink(t *testing.T) {
	for _, tc := range []struct {
		name     string
		start    string
		estimate bool
		switchAt time.Duration
	}{
		{"estimate", "5mbit", true, 0},
		{"switch", "900kbit", false, 20 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			needLink(t)
			setRate(t, tc.start)
			t.Cleanup(func() { setRate(t, "900kbit") })
			e := newEnv(t, 5)
			l := e.lease(t, "direct")
			if tc.estimate {
				for range 3 {
					e.s.Observe(
						mgroup,
						linksched.Sample{Kind: linksched.SampleTransfer, Bytes: 125_000, Time: time.Second},
					)
				}
			}
			sess, err := l.Client().NewSession()
			if err != nil {
				t.Fatal(err)
			}
			in, _ := sess.StdinPipe()
			if err = sess.Start("sink"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			up := schedstream.NewUpload(ctx, e.s, linksched.Request{Group: mgroup, Key: "direct"}, in)
			e.sl.mu.Lock()
			before := e.sl.n[linksched.SampleTransfer]
			e.sl.mu.Unlock()
			t0 := time.Now()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = io.Copy(up, io.LimitReader(zeros{}, 64<<20))
				_ = up.Close()
				_ = in.Close()
			}()
			switched := tc.switchAt == 0
			last, lastAt := int64(0), t0
			tick := time.NewTicker(250 * time.Millisecond)
			defer tick.Stop()
			for open := true; open; {
				select {
				case <-done:
					open = false
				case <-tick.C:
				}
				n := e.node.sunk.Load()
				up.Arrived(n)
				if !switched && time.Since(t0) >= tc.switchAt {
					switched = true
					setRate(t, "5mbit")
					t.Logf("RESULT %s: the link goes to 5 Mbit/s at %.1fs", tc.name, time.Since(t0).Seconds())
				}
				if d := time.Since(lastAt); d >= 5*time.Second || !open {
					e.sl.mu.Lock()
					samples := e.sl.n[linksched.SampleTransfer] - before
					e.sl.mu.Unlock()
					t.Logf(
						"RESULT %s at %4.1fs: %5.0f kbit/s delivered in the last %.0fs, %d transfer samples so far, state %v",
						tc.name,
						time.Since(t0).Seconds(),
						float64(n-last)*8/d.Seconds()/1000,
						d.Seconds(),
						samples,
						e.s.State(mgroup).Link,
					)
					last, lastAt = n, time.Now()
				}
			}
			_ = sess.Close()
			e.sl.dump(t)
		})
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// brokerSize is the size of the broker upload of the plugins.
const brokerSize = 6400 << 10

// command runs one remote command on node, under the scheduler in class c when sched is set, or
// straight on its session as the plugins do today; it returns its time, the wait for a place
// included.
func (e *env) command(
	l *sshaccess.Lease,
	node string,
	c linksched.Class,
	cmd string,
	sched bool,
) (time.Duration, error) {
	st := time.Now()
	run := func() error {
		sess, err := l.Client().NewSession()
		if err != nil {
			return err
		}
		defer sess.Close()
		_, err = sess.Output(cmd)
		return err
	}
	var err error
	if sched {
		err = schedssh.Run(
			context.Background(),
			e.s,
			linksched.Request{Class: c, Group: mgroup, Key: linksched.Key(node)},
			l.Ended(),
			lossOf(l),
			func(*schedstream.Stream) error { return run() },
		)
	} else {
		err = run()
	}
	return time.Since(st), err
}

// upload sends size bytes to the node "direct" as the broker upload: through schedstream's Upload
// with the node's counts when sched is set, straight into the session otherwise. It returns when
// the node has all bytes.
func (e *env) upload(t *testing.T, l *sshaccess.Lease, size int64, sched bool) time.Duration {
	t.Helper()
	sess, err := l.Client().NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	in, _ := sess.StdinPipe()
	if err = sess.Start("sink"); err != nil {
		t.Fatal(err)
	}
	base := e.node.sunk.Load()
	var w io.Writer = in
	var up *schedstream.Upload
	if sched {
		up = schedstream.NewUpload(context.Background(), e.s, linksched.Request{Group: mgroup, Key: "direct"}, in)
		w = up
	}
	t0 := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(w, io.LimitReader(zeros{}, size))
		if up != nil {
			_ = up.Close()
		}
		_ = in.Close()
	}()
	for e.node.sunk.Load()-base < size && time.Since(t0) < 5*time.Minute {
		time.Sleep(250 * time.Millisecond)
		if up != nil {
			up.Arrived(e.node.sunk.Load() - base)
		}
	}
	took := time.Since(t0)
	<-done
	return took
}

type times []time.Duration

func (ts times) String() string {
	if len(ts) == 0 {
		return "none"
	}
	s := slices.Clone(ts)
	slices.Sort(s)
	return fmt.Sprintf("n=%d median %.2fs p90 %.2fs max %.2fs", len(s), s[len(s)/2].Seconds(),
		s[len(s)*9/10].Seconds(), s[len(s)-1].Seconds())
}

// TestMeasureThreeNodes: the case of the user. A broker upload of 6.4 MB to one node, and
// meanwhile actions (an echo every 3 s) and small reads of a page (20 KB every second) on the other
// two nodes, over one link; with the scheduler and without.
//
//nolint:paralleltest // a measurement needs the link alone
func TestMeasureThreeNodes(t *testing.T) {
	for _, sched := range []bool{true, false} {
		name := map[bool]string{true: "sched", false: "none"}[sched]
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, 13) // 4 sessions for each of the 3 nodes, and the upload
			la, lb, lc := e.lease(t, "direct"), e.lease(t, "b"), e.lease(t, "c")
			other := map[string]*sshaccess.Lease{"b": lb, "c": lc}
			before := make(times, 0, 3)
			for range 3 {
				d, _ := e.command(lb, "b", linksched.ClassInteractive, "echo", sched)
				before = append(before, d)
			}
			var mu sync.Mutex
			var actions, reads times
			var failed atomic.Int32
			stop := make(chan struct{})
			var wg sync.WaitGroup
			loop := func(every time.Duration, c linksched.Class, cmd string, into *times) {
				defer wg.Done()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					case <-time.After(every):
					}
					node := []string{"b", "c"}[i%2]
					wg.Go(func() {
						d, err := e.command(other[node], node, c, cmd, sched)
						if err != nil {
							failed.Add(1)
							return
						}
						mu.Lock()
						*into = append(*into, d)
						mu.Unlock()
					})
				}
			}
			wg.Add(2)
			go loop(3*time.Second, linksched.ClassInteractive, "echo", &actions)
			go loop(time.Second, linksched.ClassView, "read", &reads)
			took := e.upload(t, la, brokerSize, sched)
			close(stop)
			wg.Wait()
			t.Logf(
				"RESULT three nodes, %s: upload of 6.4 MB %.1fs; actions before %v; actions during %v; reads during %v; %d failed",
				name,
				took.Seconds(),
				before,
				actions,
				reads,
				failed.Load(),
			)
		})
	}
}

// TestMeasureUploadAlone: the broker upload of 6.4 MB alone on the link, with the scheduler and
// without: what the scheduler costs a transfer that nobody competes with.
//
//nolint:paralleltest // a measurement needs the link alone
func TestMeasureUploadAlone(t *testing.T) {
	for _, sched := range []bool{true, false} {
		name := map[bool]string{true: "sched", false: "none"}[sched]
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, 13)
			took := e.upload(t, e.lease(t, "direct"), brokerSize, sched)
			t.Logf("RESULT upload alone, %s: 6.4 MB in %.1fs, %.0f kbit/s", name, took.Seconds(),
				float64(brokerSize)*8/took.Seconds()/1000)
		})
	}
}
