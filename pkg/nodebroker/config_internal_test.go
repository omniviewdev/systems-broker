package nodebroker

import (
	"strings"
	"testing"
	"testing/fstest"
)

// A program that builds its configuration wrong must learn it at its start,
// and not as a broker that never starts on a node.
func TestMisuseIsRefusedAtConstruction(t *testing.T) {
	t.Parallel()
	texts := Texts{Enable: "a", Install: "b", Closed: "c", Reconnect: "d"}
	for name, c := range map[string]*Config{
		"no owner":            {Texts: texts},
		"owner with a space":  {Owner: "example program", Texts: texts},
		"owner too long":      {Owner: strings.Repeat("a", maxOwnerBytes+1), Texts: texts},
		"a sentence is empty": {Owner: "example", Texts: Texts{Enable: "a", Install: "b", Reconnect: "d"}},
	} {
		if !panics(func() { New(c) }) {
			t.Errorf("%s: accepted", name)
		}
	}
	New(&Config{Owner: strings.Repeat("a", maxOwnerBytes), Texts: texts}).Close()
	if got := len(OwnerID(strings.Repeat("a", maxOwnerBytes), "c", "n", "u")); got != 64 {
		t.Errorf("the longest owner gives %d bytes, want the 64 that bootstrap permits", got)
	}

	for _, cache := range []string{"", ".", "..", "../x", "a/b", "/abs"} {
		if !panics(func() { NewSource(fstest.MapFS{}, cache) }) {
			t.Errorf("cache %q: accepted", cache)
		}
	}
	NewSource(fstest.MapFS{}, "example")
}

func panics(f func()) bool {
	did := false
	func() {
		defer func() { did = recover() != nil }()
		f()
	}()
	return did
}
