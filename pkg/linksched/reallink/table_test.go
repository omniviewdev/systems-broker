package reallink_test

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type row struct {
	cs, metric string
	none, sch  string
	limit      string
	ok         bool
}

// table collects the rows of the run and checks the limits. In the scaled form a time ratio that
// is exceeded is measured again, up to attempts in all: a machine that is loaded (tests of other
// packages run beside this one) stretches some attempts, a scheduler that is slow stretches all.
// Checks that are not of time fail at once.
type table struct {
	mu       sync.Mutex
	rows     []row
	attempts int
	misses   map[string][]string // per case, the time limits exceeded in its present attempt
}

// attempt runs one case up to tb.attempts times while only its time limits are exceeded.
func (tb *table) attempt(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	n := max(tb.attempts, 1)
	for a := 1; ; a++ {
		tb.mu.Lock()
		if tb.misses == nil {
			tb.misses = map[string][]string{}
		}
		delete(tb.misses, t.Name())
		tb.mu.Unlock()
		f(t)
		tb.mu.Lock()
		missed := tb.misses[t.Name()]
		tb.mu.Unlock()
		if len(missed) == 0 || t.Failed() {
			return
		}
		t.Logf("attempt %d of %d, load %s: %s", a, n, loadAvg(), strings.Join(missed, "; "))
		if a == n {
			t.Errorf("a time limit was exceeded in all %d attempts: %s", n, strings.Join(missed, "; "))
			return
		}
	}
}

// loadAvg is the load of the machine over the last minute, as /proc/loadavg gives it, or "?".
func loadAvg() string {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return "?"
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return "?"
	}
	return f[0] + " on " + strconv.Itoa(runtime.NumCPU()) + " CPUs"
}

func dur(d time.Duration) string {
	switch {
	case d >= 10*time.Second:
		return d.Round(100 * time.Millisecond).String()
	case d >= 10*time.Millisecond:
		return d.Round(time.Millisecond).String()
	}
	return d.Round(10 * time.Microsecond).String()
}

func (tb *table) add(r *row) {
	tb.mu.Lock()
	tb.rows = append(tb.rows, *r)
	tb.mu.Unlock()
}

// atMost asserts sched <= ratio*none + slack, and records the row.
func (tb *table) atMost(t *testing.T, cs, metric string, none, sch time.Duration, ratio float64, slack time.Duration) {
	t.Helper()
	lim := time.Duration(ratio*float64(none)) + slack
	ok := sch <= lim
	tb.add(&row{cs, metric, dur(none), dur(sch), "<= " + dur(lim) + fmt.Sprintf(" (%.2gx+%s)", ratio, dur(slack)), ok})
	if !ok {
		msg := fmt.Sprintf("%s: %s with the scheduler %s, without %s; at most %s (%.2gx + %s) allowed (ratio %.2f)",
			cs, metric, dur(sch), dur(none), dur(lim), ratio, dur(slack), float64(sch)/float64(max(none, 1)))
		tb.mu.Lock()
		retry := tb.attempts > 1
		if retry {
			if tb.misses == nil {
				tb.misses = map[string][]string{}
			}
			tb.misses[t.Name()] = append(tb.misses[t.Name()], msg)
		}
		tb.mu.Unlock()
		if !retry {
			t.Error(msg)
		}
	}
}

// info records a row that is not asserted.
func (tb *table) info(cs, metric string, none, sch time.Duration) {
	tb.add(&row{cs, metric, dur(none), dur(sch), "-", true})
}

func (tb *table) print(t *testing.T, label string) {
	t.Helper()
	tb.mu.Lock()
	defer tb.mu.Unlock()
	slices.SortStableFunc(tb.rows, func(a, b row) int { return strings.Compare(a.cs, b.cs) })
	var b bytes.Buffer
	fmt.Fprintf(&b, "\nreal-link table (%s)\n%-34s %-26s %12s %12s  %-30s\n",
		label, "case", "metric", "no scheduler", "scheduler", "limit")
	for _, r := range tb.rows {
		v := "ok"
		if !r.ok {
			v = "FAIL"
		}
		fmt.Fprintf(&b, "%-34s %-26s %12s %12s  %-30s %s\n", r.cs, r.metric, r.none, r.sch, r.limit, v)
	}
	t.Log(b.String())
}

func (m *metrics) check(t *testing.T, cs string) {
	t.Helper()
	for _, err := range m.errs {
		t.Errorf("%s: %v", cs, err)
	}
}
