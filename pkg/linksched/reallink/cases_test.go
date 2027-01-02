// Package reallink runs the link scheduler on real clocks and real goroutines
// over an emulated slow link: a local TCP proxy with a delay, a rate and a
// buffer. Each case runs without the scheduler and with it, in the same run and
// at the same time on separate links, prints a table, and asserts by ratio.
//
// A small scaled case (rates as the real link, times and sizes one tenth) always
// runs and takes about 15 seconds. The full case of the contract (800 ms round
// trip, 0.9 Mbit/s, a 6 MB upload; about 5 minutes) runs when
// LINKSCHED_REALLINK is set:
//
//	LINKSCHED_REALLINK=1 go test -v -timeout 20m ./pkg/linksched/reallink/
//
// The limits are ratios of the time without the scheduler with a slack of a few
// round trips, so that they hold on a busy machine: they are loose on purpose
// and a failure means a different order of magnitude, not a noisy run.
package reallink_test

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

func realProfile() profile {
	return profile{
		name: "real", rtt: 800 * time.Millisecond, mbit: 0.9, buf: 32 << 10, places: 6, conns: 6,
		item: 2048, poll: 1024, upload: 6_000_000, polls: 8, pollEvery: time.Second,
		pages: []time.Duration{15 * time.Second, 45 * time.Second}, actionAt: 20 * time.Second,
		sample: 2 * time.Second, max: 14 * time.Minute,
	}
}

// scaledProfile has the rates of the real link and one tenth of its times and sizes. The
// thresholds of the link state are scaled with the round trip.
func scaledProfile() profile {
	return profile{
		name: "scaled", rtt: 80 * time.Millisecond, mbit: 0.9, buf: 32 << 10, places: 6, conns: 6,
		item: 256, poll: 128, upload: 240_000, polls: 8, pollEvery: 100 * time.Millisecond,
		pages: []time.Duration{600 * time.Millisecond, 1600 * time.Millisecond}, actionAt: 500 * time.Millisecond,
		sample: 500 * time.Millisecond, max: 40 * time.Second,
		tune: linksched.Tuning{
			RTTIn: 40 * time.Millisecond, RTTOut: 30 * time.Millisecond, QueueAbove: 10 * time.Millisecond,
			GoodTime: 6 * time.Second, SampleMaxAge: 12 * time.Second, ShareWindow: time.Second,
			LowerDelay: 200 * time.Millisecond, ChunkTime: 25 * time.Millisecond,
		},
	}
}

// pair runs the same scenario without and with the scheduler, at the same time, each on a link of its own.
func pair(t *testing.T, p *profile, o *opts) (*metrics, *metrics) {
	t.Helper()
	var none, sch *metrics
	var wg sync.WaitGroup
	for _, m := range []mode{modeNone, modeSched} {
		wg.Go(func() {
			e := newEnv(t, p, m)
			defer e.close()
			r := e.run(o)
			if m == modeNone {
				none = r
			} else {
				sch = r
			}
		})
	}
	wg.Wait()
	return none, sch
}

//nolint:paralleltest // it measures time: nothing may run beside the fast-link case
func TestRealLink(t *testing.T) {
	if runtime.GOOS != "linux" && os.Getenv("LINKSCHED_REALLINK") == "" {
		t.Skip("it measures time: it runs on Linux, elsewhere only with LINKSCHED_REALLINK")
	}
	p := scaledProfile()
	label := "scaled: 80 ms, 0.9 Mbit/s, 240 KB upload"
	if os.Getenv("LINKSCHED_REALLINK") != "" {
		p = realProfile()
		label = "full: 800 ms, 0.9 Mbit/s, 6 MB upload"
	}
	tb := &table{attempts: 3} // the scaled form runs in CI beside other packages: up to three attempts
	if p.name == "real" {
		tb.attempts = 1 // the full form runs alone
	}
	// The fast link runs alone: it measures time, so nothing else may load the machine.
	//nolint:paralleltest // it measures time: nothing may run beside it
	t.Run("fast", func(t *testing.T) { tb.attempt(t, func(t *testing.T) { fastLink(t, tb, p.name == "real") }) })
	//nolint:paralleltest // its cases run in parallel inside
	t.Run("slow", func(t *testing.T) { slowCases(t, tb, &p) })
	tb.print(t, label)
}

func slowCases(t *testing.T, tb *table, p *profile) {
	run := func(name string, f func(t *testing.T)) {
		t.Run(name, func(t *testing.T) { t.Parallel(); tb.attempt(t, f) })
	}
	rtt2 := 2 * p.rtt

	// A page of 20 reads on an idle link: the scheduler must not make it slower.
	run("page-alone", func(t *testing.T) {
		n, s := pair(t, p, &opts{pages: true})
		n.check(t, "page-alone")
		s.check(t, "page-alone")
		tb.atMost(t, "page alone", "20 reads", median(n.pages), median(s.pages), 1.5, rtt2)
	})

	// The page beside the upload in chunks and the polls.
	bufs := []int{32 << 10}
	if p.name == "real" {
		bufs = append(bufs, 512<<10)
	}
	for _, b := range bufs {
		q := *p
		q.buf = b
		run(fmt.Sprintf("page+upload+polls buf %dK", b>>10), func(t *testing.T) { pageUploadPolls(t, tb, &q) })
	}

	// The upload alone, beside a silent held stream, and beside polls: nothing
	// else wants the link, so it must go as fast as without.
	// Three nodes behind the one bottleneck are one group, the node is the key: the upload of
	// node a must not slow the pages of nodes b and c (much) on a small buffer, and must make them
	// clearly faster on a large one. Each node has its own places in the plugin: three times as many.
	for _, b := range []int{32 << 10, 512 << 10} {
		q := *p
		q.buf, q.places, q.conns = b, 3*p.places, 3*p.conns
		run(fmt.Sprintf("three nodes one group buf %dK", b>>10), func(t *testing.T) { threeNodes(t, tb, &q) })
	}

	run("twelve short uploads", func(t *testing.T) {
		q := *p
		q.upload = 40_000
		uploadBeside(t, tb, &q, "twelve short uploads of 40 KB", &opts{upload: true, short: 12}, 1.5, false)
	})
	run("slow source on a fast link", func(t *testing.T) { slowSourceCase(t, tb, p) })
	run("upload alone", func(t *testing.T) { uploadBeside(t, tb, p, "upload alone", &opts{upload: true}, 1.3, false) })
	run("upload+held stream", func(t *testing.T) {
		uploadBeside(t, tb, p, "upload+held stream", &opts{upload: true, watch: true}, 1.3, false)
	})
	run("upload+polls", func(t *testing.T) {
		uploadBeside(t, tb, p, "upload+polls", &opts{upload: true, polls: true}, 1.5, true)
	})
	run("action beside upload, 1 place", func(t *testing.T) { actionBesideUpload(t, tb, p, false) })
	run("action beside upload, 1 place, blind", func(t *testing.T) { actionBesideUpload(t, tb, p, true) })
	run("link gets faster", func(t *testing.T) { linkGetsFaster(t, tb, p, true) })
	run("link gets faster, alone", func(t *testing.T) { linkGetsFaster(t, tb, p, false) })
	run("link 100x faster, one sample", func(t *testing.T) { linkFarFasterOneSample(t, tb, p) })
	run("upload beside constant polls", func(t *testing.T) { uploadBesideConstantPolls(t, tb, p) })
	run("naive throughput report", func(t *testing.T) { naiveThroughputReport(t, tb, p) })
}

func pageUploadPolls(t *testing.T, tb *table, q *profile) {
	cs := fmt.Sprintf("page+upload+polls buf %dK", q.buf>>10)
	n, s := pair(t, q, &opts{upload: true, polls: true, pages: true})
	n.check(t, cs)
	s.check(t, cs)
	rtt2 := 2 * q.rtt
	pages, slack := 1.5, rtt2
	if q.buf > 32<<10 { // a large buffer: the page goes before the queue that the upload would make
		pages, slack = 0.3, 0
	}
	tb.atMost(t, cs, "slowest page", maxOf(n.pages), maxOf(s.pages), pages, slack)
	tb.atMost(t, cs, "median poll", median(n.pollLat), median(s.pollLat), 3, rtt2)
	tb.atMost(t, cs, "upload", n.upload, s.upload, 2, rtt2)
}

func uploadBeside(t *testing.T, tb *table, p *profile, cs string, o *opts, ratio float64, polls bool) {
	n, s := pair(t, p, o)
	n.check(t, cs)
	s.check(t, cs)
	tb.atMost(t, cs, "upload", n.upload, s.upload, ratio, 2*p.rtt)
	if polls {
		tb.atMost(t, cs, "median poll", median(n.pollLat), median(s.pollLat), 3, 2*p.rtt)
	}
}

// actionBesideUpload: an action of a person beside a transfer on one place. The
// baseline is the action alone on an idle link; the transfer may cost it a few round trips.
func actionBesideUpload(t *testing.T, tb *table, p *profile, blind bool) {
	q := *p
	q.blind = blind
	q.places, q.conns = 1, 8
	alone := q
	alone.actionAt = 0
	both := &opts{upload: true, action: true}
	cfg := []struct {
		p *profile
		m mode
		o *opts
	}{{&alone, modeNone, &opts{action: true}}, {&q, modeNone, both}, {&q, modeSched, both}}
	res := make([]*metrics, len(cfg))
	var wg sync.WaitGroup
	for i := range cfg {
		wg.Go(func() {
			e := newEnv(t, cfg[i].p, cfg[i].m)
			defer e.close()
			res[i] = e.run(cfg[i].o)
		})
	}
	wg.Wait()
	for _, r := range res {
		r.check(t, "action")
	}
	cs := "action beside upload, 1 place"
	if blind {
		cs += ", blind"
	}
	tb.info(cs, "beside upload, no sched", res[0].action, res[1].action)
	tb.atMost(t, cs, "action (vs alone)", res[0].action, res[2].action, 4, 5*p.rtt)
}

// linkGetsFaster: the link becomes ten times faster while a transfer is paced, beside polls or
// alone. The transfer must find the new speed. The pollers ask as a plugin does: each pauses
// twice the poll interval of the profile between two polls (2 s at full scale), so that the
// polls leave places free. Pollers that ask again at once keep work waiting all the time; then
// the order gives the places to Background, and the transfer gets its minimum share only:
// that is uploadBesideConstantPolls, not this case.
func linkGetsFaster(t *testing.T, tb *table, p *profile, polls bool) {
	q := *p
	q.speedUpAt, q.upload, q.pollEvery = 3*time.Second, 2_000_000, 2*p.pollEvery
	if p.name == "real" {
		q.speedUpAt, q.upload = 60*time.Second, 20_000_000
	}
	cs := "link 10x faster while paced"
	if !polls {
		cs = "link 10x faster, upload alone"
	}
	n, s := pair(t, &q, &opts{upload: true, polls: polls})
	n.check(t, cs)
	s.check(t, cs)
	tb.atMost(t, cs, "time to half the new rate", n.tFast, s.tFast, 3, 25*p.rtt)
	tb.atMost(t, cs, "upload", n.upload, s.upload, 2, 25*p.rtt)
}

// uploadBesideConstantPolls: the pollers of the profile ask again soon after each answer and keep Background work waiting for a
// place all the time. By the order of the contract Background goes before Bulk, and the transfer
// keeps its minimum share (10 % of the cost of all classes): it must end, at no less than a
// tenth of the link. Nothing more is asserted: the link is not the limit here, the places are.
func uploadBesideConstantPolls(t *testing.T, tb *table, p *profile) {
	q := *p
	cs := "upload beside constant polls"
	n, s := pair(t, &q, &opts{upload: true, polls: true})
	n.check(t, cs)
	s.check(t, cs)
	share := time.Duration(float64(q.upload) / (0.1 * q.mbit * 1e6 / 8) * float64(time.Second))
	tb.atMost(t, cs, "upload (minimum share)", share, s.upload, 1, 25*p.rtt)
	tb.info(cs, "upload", n.upload, s.upload)
}

// naiveThroughputReport: a wrapper that reports the throughput of the paced transfer,
// waits included. The rate estimate must not spiral down: the transfer ends in
// reasonable time, and a second transfer alone afterwards goes at the speed of the link.
func naiveThroughputReport(t *testing.T, tb *table, p *profile) {
	q := *p
	q.naive = true
	cs := "naive throughput report"
	n, s := pair(t, &q, &opts{upload: true, polls: true, second: true})
	n.check(t, cs)
	s.check(t, cs)
	tb.atMost(t, cs, "upload beside polls", n.upload, s.upload, 2, 2*p.rtt)
	tb.atMost(t, cs, "second upload alone", n.upload2, s.upload2, 1.5, 2*p.rtt)
}

func threeNodes(t *testing.T, tb *table, q *profile) {
	cs := fmt.Sprintf("three nodes one group buf %dK", q.buf>>10)
	n, s := pair(t, q, &opts{upload: true, polls: true, pages: true, nodes: true})
	n.check(t, cs)
	s.check(t, cs)
	ratio, slack := 1.1, q.rtt // a small buffer: at most a tenth and one round trip slower
	if q.buf > 32<<10 {
		ratio, slack = 0.3, 0 // a large buffer: no queue stands before the pages of b and c
	}
	tb.atMost(t, cs, "slowest page of b and c", maxOf(n.pages), maxOf(s.pages), ratio, slack)
	tb.info(cs, "median poll", median(n.pollLat), median(s.pollLat))
	tb.atMost(t, cs, "upload", n.upload, s.upload, 2, 2*q.rtt)
}

// slowSourceCase: an upload whose source gives 40 KB/s on a link of 9 Mbit/s, beside polls. A wrapper
// that reports the bytes over the time in which bytes were under way sees the link, not the source:
// the group must stay Normal, and the upload must go as fast as its source.
func slowSourceCase(t *testing.T, tb *table, p *profile) {
	q := *p
	q.mbit, q.source, q.rtt = 9, 40_000, 20*time.Millisecond // a round trip below RTTIn: the link is good
	cs := "slow source on a fast link"
	n, s := pair(t, &q, &opts{upload: true, polls: true})
	n.check(t, cs)
	s.check(t, cs)
	tb.atMost(t, cs, "upload", n.upload, s.upload, 1.1, 2*q.rtt)
	tb.atMost(t, cs, "median poll", median(n.pollLat), median(s.pollLat), 1.5, 2*q.rtt)
	if s.constrained > 0 {
		t.Errorf("%s: the group was Constrained at %d looks; a slow source is no slow link", cs, s.constrained)
	}
}

// linkFarFasterOneSample: short uploads one after the other on reused connections, beside polls; the
// link becomes a hundred times faster. The wrapper samples a transfer once per connection, so after
// the speed-up one transfer sample comes, and a connection with an old high round trip reports it,
// falling. The group must leave Constrained a good time after the last round trip that is not good,
// and not wait for a transfer sample that does not come.
func linkFarFasterOneSample(t *testing.T, tb *table, p *profile) {
	q := *p
	q.speedUpAt, q.speedX, q.oneSample, q.stale = 3*time.Second, 100, true, true
	q.fastRTT = q.rtt / 40 // 800 ms to 20 ms, as a user who leaves a train for a fixed line
	q.upload, q.pollEvery = 60_000, 2*p.pollEvery
	if p.name == "real" {
		q.speedUpAt, q.upload = 40*time.Second, 1_000_000
	}
	// the last round trip that is not good comes about 5 + 20/2 sample periods after the speed-up
	good := q.tune.GoodTime
	if good == 0 {
		good = 60 * time.Second // the default good time
	}
	bound := 15*q.sample + good + 5*q.sample
	cs := "link 100x faster, one sample"
	// the uploads go on until the bound has passed, however fast they are: the run sees the state then
	n, s := pair(t, &q, &opts{upload: true, polls: true, short: 1, uploadFor: q.speedUpAt + bound + 2*q.sample})
	n.check(t, cs)
	s.check(t, cs)
	if s.tNormal == 0 || s.tNormal > bound {
		t.Errorf("%s: Normal %v after the speed-up (zero: never), want at most %v", cs, s.tNormal, bound)
	}
	tb.info(cs, "upload", n.upload, s.upload)
}
