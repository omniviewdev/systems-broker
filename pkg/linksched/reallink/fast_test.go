package reallink_test

import (
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

type fastRes struct{ serial, total, up time.Duration }

// fastLink checks that the scheduler adds nothing a person can measure on a
// fast link (1 Gbit/s, 0.2 ms round trip): serial latency, the time of many
// small calls at once, and a large upload. The runs alternate and the median of
// each is taken.
func fastLink(t *testing.T, tb *table, full bool) {
	p := profile{
		name: "fast", rtt: 200 * time.Microsecond, mbit: 1000, buf: 256 << 10, places: 16, conns: 16,
		sample: 100 * time.Millisecond, max: 5 * time.Minute, upload: 4 << 20, item: 2048,
	}
	calls := 2000
	if full {
		calls, p.upload = 10000, 32<<20
	}
	runs := 3
	if v, err := strconv.Atoi(os.Getenv("LINKSCHED_FAST_RUNS")); err == nil && v > 0 {
		runs = v
	}
	if v, err := strconv.Atoi(os.Getenv("LINKSCHED_FAST_CALLS")); err == nil && v > 0 {
		calls = v
	}
	n, s := make([]fastRes, 0, runs), make([]fastRes, 0, runs)
	for i := range runs {
		n = append(n, fastMeasure(t, &p, modeNone, calls))
		s = append(s, fastMeasure(t, &p, modeSched, calls))
		t.Logf("fast run %d: %d calls x64 without %v, with %v; serial p50 %v, %v", i+1, calls,
			n[i].total, s[i].total, n[i].serial, s[i].serial)
	}
	med := func(rs []fastRes, f func(fastRes) time.Duration) time.Duration {
		d := make([]time.Duration, 0, len(rs))
		for _, r := range rs {
			d = append(d, f(r))
		}
		return median(d)
	}
	cs := "fast link 1 Gbit/s 0.2 ms"
	serial := func(r fastRes) time.Duration { return r.serial }
	total := func(r fastRes) time.Duration { return r.total }
	up := func(r fastRes) time.Duration { return r.up }
	tb.atMost(t, cs, "serial call p50", med(n, serial), med(s, serial), 1.6, 300*time.Microsecond)
	tb.atMost(t, cs, strconv.Itoa(calls)+" calls x64", med(n, total), med(s, total), 1.6, 50*time.Millisecond)
	tb.atMost(t, cs, "upload "+strconv.Itoa(p.upload>>20)+" MB", med(n, up), med(s, up), 1.6, 100*time.Millisecond)
}

func fastMeasure(t *testing.T, p *profile, m mode, calls int) fastRes {
	e := newEnv(t, p, m)
	defer e.close()
	get := func(i int) time.Duration {
		c := linksched.ClassView
		if i%3 == 0 {
			c = linksched.ClassBackground
		}
		res := []linksched.Resource{linksched.Resource(strconv.Itoa(i % 50))}
		d, err := e.get(e.ctx, c, linksched.Key(strconv.Itoa(i%8)), res, "/get?n=2048")
		if err != nil {
			t.Errorf("fast link call: %v", err)
		}
		return d
	}
	for i := range 50 {
		get(i)
	}
	lat := make([]time.Duration, 300)
	for i := range lat {
		lat[i] = get(i)
	}
	slices.Sort(lat)
	var wg sync.WaitGroup
	ch := make(chan int)
	st := time.Now()
	for range 64 {
		wg.Go(func() {
			for i := range ch {
				get(i)
			}
		})
	}
	for i := range calls {
		ch <- i
	}
	close(ch)
	wg.Wait()
	total := time.Since(st)
	up, err := e.upload(p.upload)
	if err != nil {
		t.Errorf("fast link upload: %v", err)
	}
	return fastRes{lat[len(lat)/2], total, up}
}
