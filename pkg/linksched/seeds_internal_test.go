package linksched

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	lt "github.com/omniviewdev/systems-broker/pkg/linksched/linkschedtest"
)

// seedList is the fixed list of seeds of the normal tests.
const seedList = 120

func seedCount() uint64 {
	if n, err := strconv.Atoi(os.Getenv("LINKSCHED_SEEDS")); err == nil && n > 0 {
		return uint64(n)
	}
	return seedList
}

// seedsToRun returns the seeds of the run: the list of LINKSCHED_ONLY (comma separated), or 1 to seedCount.
func seedsToRun() []uint64 {
	var out []uint64
	if only := os.Getenv("LINKSCHED_ONLY"); only != "" {
		for f := range strings.SplitSeq(only, ",") {
			if n, err := strconv.ParseUint(strings.TrimSpace(f), 10, 64); err == nil {
				out = append(out, n)
			}
		}
		return out
	}
	for seed := uint64(1); seed <= seedCount(); seed++ {
		out = append(out, seed)
	}
	return out
}

// softRunsPer is the number of runs for each of which one run may show soft findings before the
// seed test fails: 2 of the 240 runs of the fixed list. Soft findings are judgements with a margin
// (the fairness between keys, the shares, the pace of Bulk); hard ones always fail. LINKSCHED_SOFT=strict
// makes every soft finding fail, as the sweeps over many seeds count them.
const softRunsPer = 120

// softRuns counts the runs of a seed test that showed soft findings.
type softRuns struct {
	mu   sync.Mutex
	runs map[string][]string
}

// tolerate returns the filter of the driver for one run: soft findings are noted, not failed.
func (sr *softRuns) tolerate(name string) func(*lt.Violation, []lt.Event) bool {
	if os.Getenv("LINKSCHED_SOFT") == "strict" {
		return nil
	}
	return func(v *lt.Violation, _ []lt.Event) bool {
		if v.Severity != lt.Soft {
			return false
		}
		sr.mu.Lock()
		sr.runs[name] = append(sr.runs[name], v.String())
		sr.mu.Unlock()
		return true
	}
}

// check fails t when more runs showed soft findings than runs/softRunsPer, and lists them.
func (sr *softRuns) check(t *testing.T, runs int) {
	t.Helper()
	sr.mu.Lock()
	defer sr.mu.Unlock()
	allowed := max(runs/softRunsPer, 1)
	names := make([]string, 0, len(sr.runs))
	for n := range sr.runs {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "%s: %s\n", n, sr.runs[n][0])
	}
	if len(names) > allowed {
		t.Errorf("%d of %d runs show soft findings, at most %d may:\n%s", len(names), runs, allowed, b.String())
	} else if len(names) > 0 {
		t.Logf("%d of %d runs show soft findings (at most %d may):\n%s", len(names), runs, allowed, b.String())
	}
}

func TestJudgeSeeds(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("LINKSCHED_TRACE_DIR")
	seeds := seedsToRun()
	sr := &softRuns{runs: map[string][]string{}}
	t.Cleanup(func() { sr.check(t, 2*len(seeds)) })
	for _, seed := range seeds {
		for _, small := range []bool{false, true} {
			name := fmt.Sprintf("seed%d/small=%v", seed, small)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				trace := runSeed(t, seed, small, sr.tolerate(name))
				if dir != "" {
					writeTrace(t, filepath.Join(dir, fmt.Sprintf("seed%d-small=%v.txt", seed, small)), traceText(trace))
				}
			})
		}
	}
}

// TestJudgeSeedsSameInstant runs the workloads with outside events at the same instant: the order of
// two events of one instant is not defined, so only the hard rules are judged there.
func TestJudgeSeedsSameInstant(t *testing.T) {
	t.Parallel()
	for _, seed := range seedsToRun() {
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			t.Parallel()
			trace := runWorkloadWith(t, seed, lt.WorkloadSameInstant(seed), func(v *lt.Violation, _ []lt.Event) bool {
				return v.Severity == lt.Soft
			})
			if dir := os.Getenv("LINKSCHED_TRACE_DIR"); dir != "" {
				writeTrace(t, filepath.Join(dir, fmt.Sprintf("same%d.txt", seed)), traceText(trace))
			}
		})
	}
}

// runSeed runs the workload of a seed, small or raw, and returns its trace.
func runSeed(t testing.TB, seed uint64, small bool, tolerate func(*lt.Violation, []lt.Event) bool) []lt.Event {
	t.Helper()
	ev := lt.Workload(seed)
	if small {
		ev = shrink(ev)
	}
	return runWorkloadWith(t, seed, ev, tolerate)
}

// softOnly tolerates every soft finding: for tests whose question is another one.
func softOnly(v *lt.Violation, _ []lt.Event) bool { return v.Severity == lt.Soft }

// TestSameInputSameTrace runs each seed several times and wants the same trace each time: the
// scheduler decides on the manual clock alone, whatever the goroutines do meanwhile. LINKSCHED_REPEAT
// sets the runs per seed, LINKSCHED_SPIN a number of goroutines that keep the processors busy.
func TestSameInputSameTrace(t *testing.T) {
	t.Parallel()
	repeat := 2
	if n, err := strconv.Atoi(os.Getenv("LINKSCHED_REPEAT")); err == nil && n > 1 {
		repeat = n
	}
	seeds := seedsToRun()
	if os.Getenv("LINKSCHED_ONLY") == "" && os.Getenv("LINKSCHED_SEEDS") == "" {
		seeds = seeds[:8]
	}
	if n, err := strconv.Atoi(os.Getenv("LINKSCHED_SPIN")); err == nil && n > 0 {
		stop := make(chan struct{})
		t.Cleanup(func() { close(stop) })
		for range n {
			go spin(stop)
		}
	}
	for _, seed := range seeds {
		for _, small := range []bool{false, true} {
			t.Run(fmt.Sprintf("seed%d/small=%v", seed, small), func(t *testing.T) {
				t.Parallel()
				sameTraces(t, seed, small, repeat)
			})
		}
	}
}

// sameTraces runs a seed repeat times and fails when a trace differs from the first. With
// LINKSCHED_TRACE_DIR, it writes both traces there.
func sameTraces(t *testing.T, seed uint64, small bool, repeat int) {
	t.Helper()
	first := traceText(runSeed(t, seed, small, softOnly)) // the question here is the trace, not the judge
	sum := sha256.Sum256([]byte(first))
	for i := 2; i <= repeat; i++ {
		text := traceText(runSeed(t, seed, small, softOnly))
		if got := sha256.Sum256([]byte(text)); got != sum {
			if dir := os.Getenv("LINKSCHED_TRACE_DIR"); dir != "" {
				base := filepath.Join(dir, fmt.Sprintf("seed%d-small=%v", seed, small))
				writeTrace(t, base+"-run1.txt", first)
				writeTrace(t, fmt.Sprintf("%s-run%d.txt", base, i), text)
			}
			t.Fatalf("run %d gave the trace %x, run 1 gave %x", i, got[:8], sum[:8])
		}
	}
	t.Logf("trace %x in %d runs", sum[:8], repeat)
}

func writeTrace(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
		t.Error(err)
	}
}

// spin keeps one processor busy until stop is closed.
func spin(stop chan struct{}) {
	for {
		select {
		case <-stop:
			return
		default:
			runtime.Gosched()
		}
	}
}

// traceText is the trace as text, one event per line.
func traceText(trace []lt.Event) string {
	var b strings.Builder
	for i := range trace {
		fmt.Fprintf(&b, "%v %#v\n", trace[i], trace[i])
	}
	return b.String()
}

// FuzzScheduler runs random workloads of the judge against the scheduler.
func FuzzScheduler(f *testing.F) {
	for seed := uint64(1); seed <= 12; seed++ {
		f.Add(seed, true)
		f.Add(seed, false)
	}
	f.Fuzz(func(t *testing.T, seed uint64, small bool) {
		runSeed(t, seed, small, softOnly) // a finding with a margin is no failure of a random input
	})
}

// TestStarvedShareIsSeen drives a constant load of Interactive work and a stream of small
// Background and Bulk pieces through one place. The judge forgives one largest piece, so the
// pieces are small: a scheduler that does not keep the minimum shares fails this test.
func TestStarvedShareIsSeen(t *testing.T) {
	t.Parallel()
	var ev []lt.Event
	id := lt.ID(0)
	add := func(at time.Duration, c lt.Class, run time.Duration, key string) {
		id++
		e := lt.Event{At: at, Kind: lt.EvRequest, ID: id, Class: c, Group: "g0", Key: key}
		e.Plan.Run = run
		e.Plan.Usage = lt.Usage{BytesSent: 100, BytesReceived: 1000, Duration: run}
		ev = append(ev, e)
	}
	for i := range 400 {
		at := time.Duration(i) * 50 * time.Millisecond
		add(at, lt.Interactive, 60*time.Millisecond, "k0") // more than the place can carry
		if i%4 == 0 {
			add(at, lt.Background, 60*time.Millisecond, "k1")
		}
		if i%8 == 0 {
			add(at, lt.Bulk, 60*time.Millisecond, "k2")
		}
	}
	ev = append(ev, lt.Event{At: 40 * time.Second, Kind: lt.EvClose})
	runWorkload(t, 3, ev) // seed 3 gives group g0 one place
}
