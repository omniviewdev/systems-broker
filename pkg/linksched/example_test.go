package linksched_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

func newScheduler() *linksched.Scheduler {
	const places = 4
	s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return places }})
	if err != nil {
		panic(err)
	}
	return s
}

// A plain call: an action of a person asks for a place and gives it back when it is done.
func ExampleScheduler_Acquire() {
	s := newScheduler()
	defer func() { _ = s.Close() }()
	g, err := s.Acquire(context.Background(), linksched.Request{
		Class: linksched.ClassInteractive, Group: "cluster-a", Key: "node-1",
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer g.Done(linksched.Usage{BytesSent: 300, BytesReceived: 2000})
	fmt.Println(g.Class())
	// Output: Interactive
}

// A visible resource: work for a resource that a view shows is View work, the same work for a hidden one is Background work.
func ExampleScheduler_SetView() {
	s := newScheduler()
	defer func() { _ = s.Close() }()
	_ = s.SetView("tab-1", linksched.View{Resources: []linksched.Resource{"guest-100"}}, time.Minute)
	for _, res := range []linksched.Resource{"guest-100", "guest-200"} {
		g, err := s.Acquire(context.Background(), linksched.Request{
			Class: linksched.ClassBackground, Group: "cluster-a", Key: "node-1", Resources: []linksched.Resource{res},
		})
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println(res, g.Class())
		g.Done(linksched.Usage{})
	}
	// Output:
	// guest-100 View
	// guest-200 Background
}

// A large transfer asks for budget in chunks. While the throughput is not known, it starts at 4 KiB and grows.
func ExampleGrant_Wait() {
	s := newScheduler()
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	g, err := s.Acquire(ctx, linksched.Request{Class: linksched.ClassBulk, Group: "cluster-a", Key: "node-1"})
	if err != nil {
		fmt.Println(err)
		return
	}
	const total = 100 << 10
	sent, chunks := 0, 0
	for sent < total {
		n := min(g.ChunkSize(), int64(total-sent))
		if werr := g.Wait(ctx, n); werr != nil {
			fmt.Println(werr)
			return
		}
		sent += int(n)
		chunks++
	}
	g.Done(linksched.Usage{BytesSent: int64(sent)})
	fmt.Println(sent, "bytes in", chunks, "chunks")
	// Output: 102400 bytes in 5 chunks
}

// A budget from outside: here it pauses Bulk for a while; work of the floor goes on.
func ExampleScheduler_SetBudget() {
	s := newScheduler()
	defer func() { _ = s.Close() }()
	s.SetBudget("cluster-a", linksched.Budget{
		Until:    time.Now().Add(time.Hour),
		PerClass: perClass(linksched.ClassBulk, linksched.Limit{Paused: true}),
	})
	_, err := s.Acquire(context.Background(), linksched.Request{
		Class: linksched.ClassBulk, Group: "cluster-a", Key: "node-1", MaxWait: time.Millisecond,
	})
	fmt.Println(errors.Is(err, linksched.ErrLinkWait), s.State("cluster-a").Budget)
	g, err := s.Acquire(context.Background(), linksched.Request{
		Class: linksched.ClassHealth, Group: "cluster-a", Key: "node-1",
	})
	fmt.Println(err)
	g.Done(linksched.Usage{})
	// Output:
	// true true
	// <nil>
}

// Callers that need the same read share one read.
func ExampleDo() {
	s := newScheduler()
	defer func() { _ = s.Close() }()
	v, err := linksched.Do(context.Background(), s,
		linksched.Request{Class: linksched.ClassHealth, Group: "cluster-a", Key: "node-1"}, "status/node-1",
		func(context.Context) (string, error) { return "healthy", nil })
	fmt.Println(v, err)
	// Output: healthy <nil>
}
