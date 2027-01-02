package sshaccess

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/sshroute"
)

type sampleLog struct {
	mu   sync.Mutex
	seen []LinkSample
}

func (l *sampleLog) add(_ string, s LinkSample) {
	l.mu.Lock()
	l.seen = append(l.seen, s)
	l.mu.Unlock()
}

func (l *sampleLog) count(k SampleKind) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.seen {
		if s.Kind == k {
			n++
		}
	}
	return n
}

// withSamples is an env whose manager reports its samples to the log.
func withSamples(t *testing.T) (*env, *sampleLog) {
	t.Helper()
	e := newEnv(t, true)
	log := &sampleLog{}
	e.m = newManager(t, &Config{Texts: testTexts(), Section: e.ssh, Resolver: &fakeAPI{}, Samples: log.add})
	e.m.sampleLocal = true // the test server listens on loopback
	return e, log
}

func TestALoopbackConnectionGivesNoSample(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true)
	log := &sampleLog{}
	e.m = newManager(t, &Config{Texts: testTexts(), Section: e.ssh, Resolver: &fakeAPI{}, Samples: log.add})
	lease := acquire(t, e.m, "pve1")
	e.srv.Drop()
	<-lease.Ended()
	lease.Release()
	time.Sleep(100 * time.Millisecond)
	log.mu.Lock()
	defer log.mu.Unlock()
	if len(log.seen) != 0 {
		t.Fatalf("a loopback connection gave samples: %+v", log.seen)
	}
}

func TestALostConnectionIsASampleAndACloseIsNot(t *testing.T) {
	t.Parallel()
	e, log := withSamples(t)
	lease := acquire(t, e.m, "pve1")
	e.srv.Drop()
	select {
	case <-lease.Ended():
	case <-time.After(5 * time.Second):
		t.Fatal("lease not ended after the connection dropped")
	}
	deadline := time.Now().Add(5 * time.Second)
	for log.count(SampleLost) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := log.count(SampleLost); n != 1 {
		t.Fatalf("%d lost samples for one dropped connection", n)
	}
	lease.Release()

	e2, log2 := withSamples(t)
	l2 := acquire(t, e2.m, "pve1")
	e2.m.Close()
	<-l2.Ended()
	time.Sleep(100 * time.Millisecond)
	if n := log2.count(SampleLost); n != 0 {
		t.Fatalf("a close by the manager gave %d lost samples", n)
	}
}

func TestTheProbeOfAQuietConnectionIsAKeepaliveSample(t *testing.T) {
	t.Parallel()
	e, log := withSamples(t)
	e.m.mu.Lock()
	e.m.probeAfter = time.Millisecond
	e.m.mu.Unlock()
	first := acquire(t, e.m, "pve1")
	defer first.Release()
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	second, err := e.m.Acquire(ctx, "pve1")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	deadline := time.Now().Add(5 * time.Second) // the answer may come after the bytes that showed life
	for log.count(SampleKeepalive) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if log.count(SampleKeepalive) == 0 {
		t.Fatal("the probe's answer gave no sample")
	}
	if n := log.count(SampleConnect); n != 0 {
		t.Fatalf("a loopback connect gave %d connect samples", n)
	}
}

// A dial that every caller left before it was decided gives no sample: not its connect, which
// nobody asked for, and no lost connection, since a cancel is no failure of the link. The caller is
// canceled at the decision, under the lock: the dial has ended, and the caller can only wait for the
// lock behind it. A dial that a caller waits for gives its connect.
func TestADialThatEveryCallerLeftGivesNoSample(t *testing.T) {
	t.Parallel()
	e, log := withSamples(t)
	e.m.connectOf = func(*sshroute.Conn) time.Duration { return 5 * time.Millisecond }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.m.atDecision = cancel
	if _, err := e.m.Acquire(ctx, "pve1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Acquire = %v, want canceled", err)
	}
	if state, _ := e.m.State(context.Background(), "pve1"); state.Failure != nil {
		t.Fatalf("a canceled caller left the failure %v", state.Failure)
	}
	e.m.Close() // waits for the dial, which gives its samples after the lock
	if c, l := log.count(SampleConnect), log.count(SampleLost); c != 0 || l != 0 {
		t.Fatalf("a dial that every caller left gave %d connect and %d lost samples", c, l)
	}

	e2, log2 := withSamples(t)
	e2.m.connectOf = e.m.connectOf
	acquire(t, e2.m, "pve1").Release()
	waitFor(t, func() bool { return log2.count(SampleConnect) == 1 }) // given after the lock
}
