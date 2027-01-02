package linkgate

import (
	"net"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

func newSched(t *testing.T) *linksched.Scheduler {
	t.Helper()
	s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return 1 }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOneLossPerGroupAndSecond(t *testing.T) {
	t.Parallel()
	s := newSched(t)
	if !Lost(s, "g") {
		t.Fatal("the first loss did not pass")
	}
	RoundTrip(s, "g", 10*time.Millisecond) // shorter than the floor: the gap stays a second
	time.Sleep(300 * time.Millisecond)
	if Lost(s, "g") {
		t.Fatal("a second loss within a second passed: one event is one sample")
	}
	if !Lost(s, "other") {
		t.Fatal("the gate of one group held another")
	}
	time.Sleep(minGap)
	if !Lost(s, "g") {
		t.Fatal("a loss a second later did not pass")
	}
	RoundTrip(s, "slow", 2*time.Second)
	if !Lost(s, "slow") {
		t.Fatal("the first loss of a slow group did not pass")
	}
	time.Sleep(minGap + 100*time.Millisecond)
	if Lost(s, "slow") {
		t.Fatal("a loss within a round trip of a slow group passed")
	}
}

func TestLocalAddresses(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a    net.Addr
		want bool
	}{
		{&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}, true},
		{&net.TCPAddr{IP: net.IPv6loopback}, true},
		{&net.UnixAddr{Name: "/tmp/s", Net: "unix"}, true},
		{&net.TCPAddr{IP: net.IPv4(192, 0, 2, 1)}, false},
		{(*net.TCPAddr)(nil), false},
		{nil, false},
	} {
		if got := Local(c.a); got != c.want {
			t.Errorf("Local(%v) = %v", c.a, got)
		}
	}
	if !LocalAddress("localhost:22") || !LocalAddress("[::1]:22") || LocalAddress("node1:22") {
		t.Error("LocalAddress")
	}
}

// A round trip of zero was below the step of the clock (Windows): it is a fast link, and the group
// becomes Normal.
func TestARoundTripOfZeroIsAFastLink(t *testing.T) {
	t.Parallel()
	s := newSched(t)
	RoundTrip(s, "windows", 0)
	if st := s.State("windows"); st.Link != linksched.StateNormal {
		t.Fatalf("a round trip of zero left the group %+v", st)
	}
}

// The registry does not grow with group names: an entry not used for idleAfter, and the entries
// of a collected scheduler, go when new entries come.
func TestTheGatesStayBounded(t *testing.T) {
	t.Parallel()
	r := &registry{m: map[key]*state{}}
	s := newSched(t)
	now := time.Now()
	func() {
		gone, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return 1 }})
		if err != nil {
			t.Fatal(err)
		}
		_ = gone.Close()
		r.entry(gone, "collected", now)
	}()
	for i := range pruneAt - 1 { // the registry is full: the next new entry cleans it
		r.entry(s, linksched.Group("old-"+strconv.Itoa(i)), now.Add(-idleAfter))
	}
	for range 3 { // a weak pointer is cleared by the collection that finds its value unreachable
		runtime.GC()
	}
	r.entry(s, "new", now)
	if n := len(r.m); n != 1 {
		t.Fatalf("%d entries after idle and collected ones should have gone, want 1", n)
	}
}
