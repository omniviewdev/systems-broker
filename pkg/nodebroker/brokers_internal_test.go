package nodebroker

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

// fakeBroker is a running broker without a node.
type fakeBroker struct {
	done   chan struct{}
	once   sync.Once
	closed atomic.Bool
}

func newFakeBroker() *fakeBroker { return &fakeBroker{done: make(chan struct{})} }

func (f *fakeBroker) Client() *client.Client { return nil }
func (f *fakeBroker) Done() <-chan struct{}  { return f.done }
func (f *fakeBroker) Close()                 { f.closed.Store(true); f.stop() }
func (f *fakeBroker) stop()                  { f.once.Do(func() { close(f.done) }) }

// sectionNodes takes the nodes' addresses from the section alone.
type sectionNodes struct{}

func (sectionNodes) Directory(context.Context) (sshaccess.Directory, error) {
	return sshaccess.Directory{}, nil
}

func testTexts() Texts {
	return Texts{
		Enable: "Turn the broker on.", Install: "Install a build with the broker.",
		Closed: "The connection was stopped.", Reconnect: "Connect again.",
	}
}

// cluster is an SSH manager for nodes node1 and node2 on one in-process SSH
// server that accepts the key of user root, with the broker enabled or not.
type cluster struct {
	srv *sshtest.Server
	ssh *sshaccess.Manager
	b   *Brokers
}

// clusterSetup changes how newCluster builds a cluster.
type clusterSetup struct {
	exec   sshtest.ExecFunc
	keep   bool
	source *Source
}

func newCluster(t *testing.T, enabled, trusted bool, setups ...func(*clusterSetup)) *cluster {
	t.Helper()
	var setup clusterSetup
	for _, change := range setups {
		change(&setup)
	}
	dir := t.TempDir()
	// A directory needs its search bit; 0700 gives nothing to others.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "id_ed25519")
	if err = os.WriteFile(key, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	accepted := sshtest.NewSigner(t).PublicKey()
	if trusted {
		var signer ssh.Signer
		if signer, err = ssh.NewSignerFromKey(private); err != nil {
			t.Fatal(err)
		}
		accepted = signer.PublicKey()
	}
	host := sshtest.NewSigner(t)
	srv := sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: accepted, User: "root", Exec: setup.exec})
	known := filepath.Join(dir, "known_hosts")
	line := knownhosts.Line([]string{knownhosts.Normalize(srv.Address())}, host.PublicKey())
	if err = os.WriteFile(known, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	node := sshsection.Node{Address: "127.0.0.1", Port: srv.Port()}
	section := &sshsection.Section{
		User: "root", Agent: new(false), IdentityFiles: []string{key}, KnownHostsFiles: []string{known},
		Nodes:  map[string]sshsection.Node{"node1": node, "node2": node},
		Broker: sshsection.Broker{Enabled: enabled, KeepBroker: setup.keep},
	}
	m, err := sshaccess.NewManager(&sshaccess.Config{Section: section, Resolver: sectionNodes{}})
	if err != nil {
		t.Fatal(err)
	}
	source := setup.source
	if source == nil {
		source = NewSource(os.DirFS(t.TempDir()), "nodebroker-test")
	}
	c := &cluster{srv: srv, ssh: m, b: New(&Config{
		SSH: m, Section: section, Source: source,
		Owner: "nodebroker-test", Cluster: "lab", Texts: testTexts(),
	})}
	t.Cleanup(c.close)
	return c
}

// close stops the brokers, then the SSH connections, as a program does.
func (c *cluster) close() {
	c.b.Close()
	c.ssh.Close()
}

// brokerEnv is a cluster with the broker enabled and starts that hand out
// fake brokers.
type brokerEnv struct {
	*cluster

	gate    chan struct{}
	started []*fakeBroker
	mu      sync.Mutex
	opens   atomic.Int32
}

func newBrokerEnv(t *testing.T) *brokerEnv {
	t.Helper()
	e := &brokerEnv{cluster: newCluster(t, true, true)}
	e.b.bundled = func() error { return nil }
	e.b.open = func(ctx, _ context.Context, _ string, _ *sshaccess.Lease) (conn, string, error) {
		e.opens.Add(1)
		if e.gate != nil {
			select {
			case <-e.gate:
			case <-ctx.Done():
				return nil, "", ctx.Err()
			}
		}
		f := newFakeBroker()
		e.mu.Lock()
		e.started = append(e.started, f)
		e.mu.Unlock()
		return f, "v-test", nil
	}
	return e
}

func (e *brokerEnv) last() *fakeBroker {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.started[len(e.started)-1]
}

func acquireBroker(t *testing.T, b *Brokers, node string) *Lease {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	lease, err := b.Acquire(ctx, node)
	if err != nil {
		t.Fatalf("Acquire(%s): %v", node, err)
	}
	return lease
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func brokerClass(err error) sshaccess.Class {
	if e, ok := errors.AsType[*sshaccess.Error](err); ok {
		return e.Class
	}
	return ""
}

// Without broker.enabled nothing starts, and the failure says how to turn it
// on in the program's words.
func TestABrokerIsOffUnlessTheSectionEnablesIt(t *testing.T) {
	t.Parallel()
	c := newCluster(t, false, true)
	_, err := c.b.Acquire(context.Background(), "node1")
	if brokerClass(err) != ClassOff {
		t.Fatalf("Acquire = %v", err)
	}
	if failure, _ := errors.AsType[*sshaccess.Error](err); failure.Suggestion != testTexts().Enable {
		t.Fatalf("suggestion %q", failure.Suggestion)
	}
	if c.b.Status("node1").State != Off || c.srv.Accepted() != 0 {
		t.Fatal("a cluster without broker.enabled shows or starts a broker")
	}
}

// Views that need one node's broker at once share one start and one broker.
func TestOneStartServesEveryWaitingView(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	e.gate = make(chan struct{})
	var wg sync.WaitGroup
	leases := make(chan *Lease, 5)
	for range 5 {
		wg.Go(func() { leases <- acquireBroker(t, e.b, "node1") })
	}
	waitUntil(t, func() bool { return e.b.Status("node1").State == Starting })
	close(e.gate)
	wg.Wait()
	close(leases)
	for l := range leases {
		l.Release()
	}
	if e.opens.Load() != 1 || e.srv.Accepted() != 1 {
		t.Fatalf("opens %d, SSH connections %d", e.opens.Load(), e.srv.Accepted())
	}
	if s := e.b.Status("node1"); s.State != Ready || s.Version != "v-test" {
		t.Fatalf("status %+v", s)
	}
}

// A view that leaves does not stop the start for the others, and a broker
// nobody uses closes after the idle time; the next view starts a new one.
func TestAnIdleBrokerClosesAndTheNextViewStartsOne(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	e.b.idle = 50 * time.Millisecond
	acquireBroker(t, e.b, "node1").Release()
	first := e.last()
	waitUntil(t, func() bool { return first.closed.Load() && e.b.Status("node1").State == Idle })
	acquireBroker(t, e.b, "node1").Release()
	if e.opens.Load() != 2 {
		t.Fatalf("opens %d", e.opens.Load())
	}
}

func TestALeaseKeepsTheBrokerPastTheIdleTime(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	e.b.idle = 50 * time.Millisecond
	lease := acquireBroker(t, e.b, "node1")
	time.Sleep(200 * time.Millisecond)
	if e.last().closed.Load() {
		t.Fatal("a broker in use was closed for being idle")
	}
	lease.Release()
}

// A broker that stops, or whose SSH connection ends, is "lost" with a
// reason, and the next view starts a new one.
func TestALostBrokerIsShownAndStartedAgain(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	lease := acquireBroker(t, e.b, "node1")
	e.last().stop()
	waitUntil(t, func() bool { return e.b.Status("node1").State == Lost })
	if s := e.b.Status("node1"); s.Failure == nil || s.Failure.Class != ClassLost {
		t.Fatalf("status %+v", s)
	}
	lease.Release()
	acquireBroker(t, e.b, "node1").Release()

	e.srv.Drop()
	waitUntil(t, func() bool { return e.b.Status("node1").State == Lost })
	// The status turns Lost first and the broker is closed after it, on its
	// own goroutine: wait for the close, do not assume it happened.
	waitUntil(t, func() bool { return e.last().closed.Load() })
	acquireBroker(t, e.b, "node1").Release()
	if e.opens.Load() != 3 {
		t.Fatalf("opens %d", e.opens.Load())
	}
}

func TestClosingStopsEveryBroker(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	lease := acquireBroker(t, e.b, "node1")
	e.close()
	if !e.last().closed.Load() {
		t.Fatal("a running broker survived the stop")
	}
	_, err := e.b.Acquire(context.Background(), "node2")
	if brokerClass(err) != ClassClosed {
		t.Fatalf("Acquire after the stop = %v", err)
	}
	if failure, _ := errors.AsType[*sshaccess.Error](err); failure.Message != testTexts().Closed ||
		failure.Suggestion != testTexts().Reconnect {
		t.Fatalf("closed failure %+v", failure)
	}
	lease.Release()
	waitUntil(t, func() bool { return e.srv.Conns() == 0 })
}

// At the limit, an idle broker makes room; brokers in use are never closed
// for another node.
func TestTheBrokerLimitClosesOnlyIdleBrokers(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	e.b.maxOpen = 1
	busy := acquireBroker(t, e.b, "node1")
	if _, err := e.b.Acquire(context.Background(), "node2"); brokerClass(err) != ClassLimit {
		t.Fatalf("Acquire over the limit = %v", err)
	}
	busy.Release()
	acquireBroker(t, e.b, "node2").Release()
	if e.b.Status("node1").State != Idle {
		t.Fatalf("node1: %+v", e.b.Status("node1"))
	}
}

// A start that fails is the failure of its views alone, with its reason;
// the SSH lease it took is given back.
func TestAFailedStartIsShownAndReleasesItsSSHLease(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	e.b.open = func(context.Context, context.Context, string, *sshaccess.Lease) (conn, string, error) {
		return nil, "", startFailure("node1", errors.New("no"))
	}
	if _, err := e.b.Acquire(context.Background(), "node1"); brokerClass(err) != ClassStart {
		t.Fatalf("Acquire = %v", err)
	}
	if s := e.b.Status("node1"); s.State != Failed || s.Failure == nil {
		t.Fatalf("status %+v", s)
	}
	state, err := e.ssh.State(context.Background(), "node1")
	if err != nil || state.Sessions != 0 {
		t.Fatalf("SSH state %+v, %v", state, err)
	}
}

// A build without the broker is "not bundled", in the program's words, and
// opens no SSH connection.
func TestABuildWithoutTheBrokerSaysSo(t *testing.T) {
	t.Parallel()
	c := newCluster(t, true, true)
	_, err := c.b.Acquire(context.Background(), "node1")
	if brokerClass(err) != ClassNotBundled {
		t.Fatalf("Acquire = %v", err)
	}
	if s := c.b.Status(
		"node1",
	); s.State != NotBundled || s.Failure.Suggestion != testTexts().Install ||
		c.srv.Accepted() != 0 {
		t.Fatalf("status %+v, %d SSH connections", s, c.srv.Accepted())
	}
}

func TestOwnerIDsAreValidAndDistinct(t *testing.T) {
	t.Parallel()
	a, b := OwnerID("example", "lab", "node1", "root"), OwnerID("example", "lab", "node2", "root")
	if a == b || len(a) < 8 || len(a) > 64 || OwnerID("other", "lab", "node1", "root") == a {
		t.Fatalf("%q %q", a, b)
	}
}
