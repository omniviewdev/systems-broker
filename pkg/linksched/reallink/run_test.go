package reallink_test

import (
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// opts says which work a run has.
type opts struct {
	upload bool
	second bool // a second upload alone, after the first and the polls ended
	watch  bool // an idle held stream, Background
	polls  bool
	pages  bool
	action bool
	short  int // uploads of the profile, one after the other: the time of all is the upload
	// uploadFor keeps the uploads going at least this long, so that a run lasts beyond what it waits for.
	uploadFor time.Duration
	nodes     bool // three nodes behind the one link, one group: the upload on node-a, pages and polls on node-b and node-c
}

type metrics struct {
	pages       []time.Duration // time to the data of each page of 20 reads
	pollLat     []time.Duration
	upload      time.Duration
	upload2     time.Duration
	action      time.Duration
	tFast       time.Duration // from the speed-up of the link to the first busy window at half of the new rate
	constrained int           // looks at the state of the link, every 50 ms, that found it Constrained
	tNormal     time.Duration // from the speed-up of the link to the first look that finds it Normal; zero: never
	errs        []error
}

func median(d []time.Duration) time.Duration {
	if len(d) == 0 {
		return 0
	}
	c := slices.Clone(d)
	slices.Sort(c)
	return c[len(c)/2]
}

func maxOf(d []time.Duration) time.Duration {
	return slices.Max(append([]time.Duration{0}, d...))
}

// runState is the state of one run.
type runState struct {
	e        *env
	m        *metrics
	mu       sync.Mutex
	main     sync.WaitGroup // work whose end ends the run
	pollers  sync.WaitGroup
	stop     chan struct{}
	stopOnce sync.Once
	changeAt atomic.Int64 // unix nanoseconds of the speed-up
	fastAt   atomic.Int64 // unix nanoseconds of the first fast window
	nodes    bool
}

func (r *runState) fail(what string, err error) {
	r.mu.Lock()
	r.m.errs = append(r.m.errs, fmt.Errorf("%s: %w", what, err))
	r.mu.Unlock()
}

func (r *runState) stopPolls() {
	r.stopOnce.Do(func() { close(r.stop) })
	r.pollers.Wait()
}

func (e *env) run(o *opts) *metrics {
	r := &runState{e: e, m: &metrics{}, stop: make(chan struct{}), nodes: o.nodes}
	if e.prof.speedUpAt > 0 {
		r.watchSpeed()
	}
	if o.upload {
		r.startUpload(o)
	}
	if e.s != nil {
		watch := make(chan struct{})
		defer close(watch)
		go r.watchState(watch)
	}
	if o.watch {
		go func() { _, _ = e.get(e.ctx, linksched.ClassBackground, "watch", nil, "/watch") }()
	}
	if o.polls {
		r.startPollers()
	}
	if o.pages {
		r.startPages()
	}
	if o.action {
		r.startAction()
	}
	r.main.Wait()
	e.stop() // ends the held stream and any poll still waiting
	r.stopPolls()
	if ch := r.changeAt.Load(); ch != 0 {
		end := r.fastAt.Load()
		if end == 0 {
			end = time.Now().UnixNano()
		}
		r.m.tFast = time.Duration(end - ch)
	}
	return r.m
}

func (r *runState) startUpload(o *opts) {
	e := r.e
	r.main.Go(func() {
		var d time.Duration
		start := time.Now()
		for i := 0; i < max(o.short, 1) || time.Since(start) < o.uploadFor; i++ {
			di, err := e.upload(e.prof.upload)
			if err != nil {
				r.fail("upload", err)
			}
			d += di
		}
		r.m.upload = d
		if !o.second {
			return
		}
		r.stopPolls()
		d, err := e.upload(e.prof.upload)
		if err != nil {
			r.fail("second upload", err)
		}
		r.m.upload2 = d
	})
}

func (r *runState) startPollers() {
	p := &r.e.prof
	for i := range p.polls {
		r.pollers.Go(func() {
			time.Sleep(time.Duration(i) * p.pollEvery / time.Duration(p.polls))
			for {
				select {
				case <-r.stop:
					return
				default:
				}
				key := linksched.Key("poll" + strconv.Itoa(i))
				if r.nodes {
					key = nodeKey(i)
				}
				d, err := r.e.get(r.e.ctx, linksched.ClassBackground, key,
					[]linksched.Resource{linksched.Resource("bg" + strconv.Itoa(i))}, "/get?n="+strconv.Itoa(p.poll))
				if err == nil {
					r.mu.Lock()
					r.m.pollLat = append(r.m.pollLat, d)
					r.mu.Unlock()
				}
				select {
				case <-r.stop:
					return
				case <-time.After(p.pollEvery):
				}
			}
		})
	}
}

func (r *runState) startPages() {
	for pi, at := range r.e.prof.pages {
		r.main.Go(func() {
			time.Sleep(at)
			d := r.page(pi)
			r.mu.Lock()
			r.m.pages = append(r.m.pages, d)
			r.mu.Unlock()
		})
	}
}

// page opens a page of 20 reads and returns the time to its data.
func (r *runState) page(pi int) time.Duration {
	e := r.e
	rs := make([]linksched.Resource, 0, 20)
	for i := range 20 {
		rs = append(rs, linksched.Resource(fmt.Sprintf("page%d-%d", pi, i)))
	}
	if e.s != nil {
		v := linksched.View{Resources: rs, Front: true}
		_ = e.s.SetView(linksched.ViewID("tab"+strconv.Itoa(pi)), v, time.Minute)
	}
	var pw sync.WaitGroup
	key := linksched.Key("node")
	if r.nodes {
		key = nodeKey(pi)
	}
	st := time.Now()
	for i := range 20 {
		pw.Go(func() {
			path := "/get?n=" + strconv.Itoa(e.prof.item)
			if _, err := e.get(e.ctx, linksched.ClassView, key, rs[i:i+1], path); err != nil {
				r.fail("page read", err)
			}
		})
	}
	pw.Wait()
	return time.Since(st)
}

func (r *runState) startAction() {
	e := r.e
	r.main.Go(func() {
		time.Sleep(e.prof.actionAt)
		d, err := e.get(e.ctx, linksched.ClassInteractive, "action", nil, "/get?n="+strconv.Itoa(e.prof.item))
		if err != nil {
			r.fail("action", err)
		}
		r.m.action = d
	})
}

// watchSpeed makes the link ten times faster at speedUpAt, and notes when the
// bytes on the link first go at half of the new rate in a window of 400 ms.
func (r *runState) watchSpeed() {
	e := r.e
	go func() {
		const tick, ticks = 100 * time.Millisecond, 4
		start := time.Now()
		x := e.prof.speedX
		if x == 0 {
			x = 10
		}
		newBps := e.px.up.bps * x
		var hist [ticks]int64
		for i := 0; e.ctx.Err() == nil; i++ {
			time.Sleep(tick)
			tot := e.px.up.tot.Load()
			old := hist[i%ticks]
			hist[i%ticks] = tot
			if r.changeAt.Load() == 0 && time.Since(start) >= e.prof.speedUpAt {
				e.px.setMbit(e.prof.mbit * x)
				if e.prof.fastRTT > 0 {
					e.px.setRTT(e.prof.fastRTT)
				}
				r.changeAt.Store(time.Now().UnixNano())
				e.fastAt.Store(time.Now().UnixNano())
				continue
			}
			if r.changeAt.Load() != 0 && r.fastAt.Load() == 0 && i >= ticks &&
				float64(tot-old)/(tick*ticks).Seconds() >= 0.5*newBps {
				r.fastAt.Store(time.Now().UnixNano())
			}
		}
	}()
}

// nodeKey is node-b or node-c: the nodes beside the one that uploads.
func nodeKey(i int) linksched.Key { return linksched.Key([]string{"node-b", "node-c"}[i%2]) }

// watchState looks at the state of the link every 50 ms and counts the looks that find it Constrained.
func (r *runState) watchState(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(50 * time.Millisecond):
		}
		st := r.e.s.State("link").Link
		r.mu.Lock()
		if st == linksched.StateConstrained {
			r.m.constrained++
		}
		if at := r.e.fastAt.Load(); at != 0 && st == linksched.StateNormal && r.m.tNormal == 0 {
			r.m.tNormal = time.Duration(time.Now().UnixNano() - at)
		}
		r.mu.Unlock()
	}
}
