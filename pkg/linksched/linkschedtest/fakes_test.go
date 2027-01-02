package linkschedtest //nolint:testpackage // the tests are written in the names of the judge, as the drivers of the core are, and read better so

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestClockFiresInOrder(t *testing.T) {
	t.Parallel()
	c := NewClock()
	a := c.NewTimer(2 * time.Second)
	b := c.NewTimer(time.Second)
	d := c.NewTimer(time.Second)
	if c.Timers() != 3 {
		t.Fatalf("Timers() = %d, want 3", c.Timers())
	}
	if next, ok := c.Next(); !ok || next != Epoch.Add(time.Second) {
		t.Fatalf("Next() = %v %v", next, ok)
	}
	c.Advance(1500 * time.Millisecond)
	for _, tm := range []Timer{b, d} {
		select {
		case at := <-tm.C():
			if at != Epoch.Add(time.Second) {
				t.Errorf("fired at %v", at)
			}
		default:
			t.Fatal("due timer did not fire")
		}
	}
	select {
	case <-a.C():
		t.Fatal("timer fired early")
	default:
	}
	if !a.Stop() || a.Stop() {
		t.Error("Stop of a waiting timer must return true once")
	}
	c.Advance(time.Hour)
	select {
	case <-a.C():
		t.Fatal("stopped timer fired")
	default:
	}
	if b.Stop() {
		t.Error("Stop of a fired timer returned true")
	}
	if got := c.Since(); got != time.Hour+1500*time.Millisecond {
		t.Errorf("Since() = %v", got)
	}
}

func TestClockChangedWakesWaiter(t *testing.T) {
	t.Parallel()
	c := NewClock()
	ch := c.Changed()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tm := c.NewTimer(time.Second)
		<-tm.C()
	}()
	<-ch
	c.Advance(time.Second)
	<-done
	if c.NewTimer(0) == nil {
		t.Fatal("NewTimer(0) returned nil")
	}
}

func TestLinkTimes(t *testing.T) {
	t.Parallel()
	c := NewClock()
	// 0.9 Mbit/s and 800 ms round trip: the slow profile of the epic.
	l := NewLink(c, Profile{Rate: 112500, RTT: 800 * time.Millisecond, QueueBytes: 200000})
	u1, err := l.Plan(0, 112500)
	if err != nil || u1.Duration != 1800*time.Millisecond {
		t.Fatalf("first call = %+v, %v; want 1.8 s", u1, err)
	}
	if got := l.RoundTrip(); got != 1800*time.Millisecond {
		t.Errorf("RoundTrip with a full queue = %v, want 1.8 s", got)
	}
	u2, _ := l.Plan(1125, 0)
	if u2.Duration != time.Second+10*time.Millisecond+800*time.Millisecond {
		t.Errorf("queued call = %v", u2.Duration)
	}
	if _, dropErr := l.Plan(0, 100000); !errors.Is(dropErr, ErrDropped) || l.Dropped() != 1 {
		t.Errorf("full queue: %v, dropped %d", dropErr, l.Dropped())
	}
	c.Advance(time.Minute)
	if got := l.RoundTrip(); got != 800*time.Millisecond {
		t.Errorf("RoundTrip of an empty link = %v", got)
	}
	if l.Moved() != 113625 {
		t.Errorf("Moved() = %d", l.Moved())
	}
	l.SetProfile(Profile{Rate: 125000000, RTT: time.Millisecond})
	if u, _ := l.Plan(0, 125000); u.Duration != 2*time.Millisecond {
		t.Errorf("fast profile = %v", u.Duration)
	}
}

func TestLinkCallBlocksOnClock(t *testing.T) {
	t.Parallel()
	c := NewClock()
	l := NewLink(c, Profile{Rate: 1000, RTT: 100 * time.Millisecond})
	ch := c.Changed()
	res := make(chan error, 1)
	go func() {
		_, err := l.Call(context.Background(), 0, 1000)
		res <- err
	}()
	<-ch
	select {
	case <-res:
		t.Fatal("call ended before the clock moved")
	default:
	}
	c.Advance(1100 * time.Millisecond)
	if err := <-res; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ch = c.Changed()
	go func() {
		_, err := l.Call(ctx, 0, 1000)
		res <- err
	}()
	<-ch
	cancel()
	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call = %v", err)
	}
}

func TestRecorderStampsTime(t *testing.T) {
	t.Parallel()
	c := NewClock()
	r := NewRecorder(c)
	r.Add(Event{Kind: EvRequest, ID: 1, Class: View, Group: "g"})
	c.Advance(time.Second)
	r.Add(Event{Kind: EvGrant, ID: 1, Class: View})
	tr := r.Trace()
	if len(tr) != 2 || tr[0].At != 0 || tr[1].At != time.Second {
		t.Fatalf("trace = %v", tr)
	}
}

func TestWorkloadDeterministicAndValid(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	for seed := range uint64(100) {
		a, b := Workload(seed), Workload(seed)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d: two different workloads", seed)
		}
		checkWorkloadValid(t, seed, a)
		// Input alone is a well-formed trace: no trace, view or invalid-request violation.
		for _, v := range Check(a, p) {
			if v.Rule == RuleTrace || v.Rule == RuleViews || v.Rule == RuleInvalid {
				t.Fatalf("seed %d: %v", seed, v)
			}
		}
	}
	if reflect.DeepEqual(Workload(1), Workload(2)) {
		t.Fatal("seeds 1 and 2 give the same workload")
	}
}

// checkWorkloadValid checks that a workload ends with Close, goes forward in time and holds valid, planned requests.
func checkWorkloadValid(t *testing.T, seed uint64, a []Event) {
	t.Helper()
	if a[len(a)-1].Kind != EvClose {
		t.Fatalf("seed %d: last event is not Close", seed)
	}
	ids := map[ID]bool{}
	for i := range a {
		e := &a[i]
		if i > 0 && e.At < a[i-1].At {
			t.Fatalf("seed %d: time goes back at %d", seed, i)
		}
		if e.Kind != EvRequest {
			continue
		}
		if ids[e.ID] || e.Class < Interactive || e.Class > Bulk || e.Group == "" {
			t.Fatalf("seed %d: invalid request %+v", seed, e)
		}
		ids[e.ID] = true
		if e.Plan.Run <= 0 {
			t.Fatalf("seed %d: request without a plan", seed)
		}
	}
}

// TestImportsStandardLibraryOnly: the package imports the standard library
// only, and not net/http.
func TestImportsStandardLibraryOnly(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, readErr := os.ReadFile(name)
		if readErr != nil {
			t.Fatal(readErr)
		}
		f, parseErr := parser.ParseFile(fset, name, src, parser.ImportsOnly)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") || path == "net/http" || strings.HasPrefix(path, "net/http/") {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
}
