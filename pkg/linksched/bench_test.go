package linksched_test

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// BenchmarkAcquireDone is the cost of one request on a fast link: a free place, no waiting.
func BenchmarkAcquireDone(b *testing.B) {
	for _, c := range []linksched.Class{linksched.ClassInteractive, linksched.ClassBulk} {
		b.Run(c.String(), func(b *testing.B) {
			s := newScheduler()
			defer func() { _ = s.Close() }()
			ctx := context.Background()
			q := linksched.Request{Class: c, Group: "cluster-a", Key: "node-1"}
			b.ReportAllocs()
			for b.Loop() {
				g, err := s.Acquire(ctx, q)
				if err != nil {
					b.Fatal(err)
				}
				g.Done(linksched.Usage{BytesReceived: 1000})
			}
		})
	}
}

// BenchmarkAcquireDoneParallel is the same with all cores asking.
func BenchmarkAcquireDoneParallel(b *testing.B) {
	s := newScheduler()
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		q := linksched.Request{Class: linksched.ClassView, Group: "cluster-a", Key: "node-1"}
		for pb.Next() {
			g, err := s.Acquire(ctx, q)
			if err != nil {
				b.Error(err)
				return
			}
			g.Done(linksched.Usage{BytesReceived: 1000})
		}
	})
}

// queue is a scheduler with one place that is held, and n requests of the class View that wait.
type queue struct {
	s       *linksched.Scheduler
	granted chan *linksched.Grant
	holder  *linksched.Grant
	next    int
}

const benchKeys = 8

func newQueue(b *testing.B, n int) *queue {
	b.Helper()
	s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return 1 }})
	if err != nil {
		b.Fatal(err)
	}
	q := &queue{s: s, granted: make(chan *linksched.Grant, n+1), next: n}
	q.holder, err = s.Acquire(
		context.Background(),
		linksched.Request{Class: linksched.ClassInteractive, Group: "g", Key: "hold"},
	)
	if err != nil {
		b.Fatal(err)
	}
	for i := range n {
		q.spawn(i)
	}
	for q.waiting() != n {
		runtime.Gosched()
	}
	return q
}

func (q *queue) waiting() int {
	for _, g := range q.s.Snapshot().Groups {
		return g.Waiting[linksched.ClassView]
	}
	return 0
}

func (q *queue) spawn(i int) {
	go func() {
		g, err := q.s.Acquire(context.Background(), linksched.Request{
			Class: linksched.ClassView, Group: "g", Key: linksched.Key(fmt.Sprint("k", i%benchKeys)),
		})
		if err == nil {
			q.granted <- g
		}
	}()
}

// turn ends the work that holds the place, takes the grant of the next, and adds a request to the queue.
func (q *queue) turn() {
	q.holder.Done(linksched.Usage{BytesReceived: 1000})
	q.holder = <-q.granted
	q.spawn(q.next)
	q.next++
}

func (q *queue) close() {
	_ = q.s.Close()
	q.holder.Done(linksched.Usage{})
	for len(q.granted) > 0 {
		(<-q.granted).Done(linksched.Usage{})
	}
}

// BenchmarkWaiting is the cost of one request that waits behind n others: it joins the queue,
// it is granted when the place before it frees, and it ends. One place, eight keys, the class View.
// The cost of the goroutine that blocks in Acquire is part of it.
func BenchmarkWaiting(b *testing.B) {
	for _, n := range []int{1, 100, 10_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			q := newQueue(b, n)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				q.turn()
			}
			b.StopTimer()
			q.close()
		})
	}
}
