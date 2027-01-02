package linksched

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"time"
)

// joinKey identifies work that callers can share: the group, the join string
// and the type of the result.
type joinKey struct {
	group Group
	join  string
	typ   any
}

// call is the shared work of one or more callers and its result.
type call[T any] struct {
	fn   func(context.Context) (T, error)
	done chan struct{}
	val  T
	err  error

	panicked *panicError // fn panicked
	goexit   bool        // fn left its goroutine with runtime.Goexit
}

// panicError is a panic in shared work, with the stack of the goroutine that ran it. Every caller
// of the work panics with it, as a caller of work that is not shared does with its own panic.
type panicError struct {
	value any
	stack []byte
}

func (e *panicError) Error() string {
	return fmt.Sprintf("linksched: panic in shared work: %v\n\n%s", e.value, e.stack)
}

// result gives the result of the work to a caller: its value and error, or its panic or Goexit.
func (c *call[T]) result() (T, error) {
	if c.panicked != nil {
		panic(c.panicked)
	}
	if c.goexit {
		runtime.Goexit()
	}
	return c.val, c.err
}

// Do runs fn under a grant. Callers with the same group and join string share
// one queued or running fn and get its result; a caller that comes after the
// work has finished starts new work, and a caller of another result type does
// not join. An empty join string joins nothing.
//
// The shared fn runs under a context of its own that carries the grant and the
// request, and nothing else of any caller. It goes on while a caller waits, and
// is cancelled when the last caller leaves. The result is shared: callers
// must not change it. A panic in a shared fn is a panic in every caller, with the stack of fn
// in the value; so is [runtime.Goexit].
// Under a context that already holds a grant of the same group, fn runs at
// once under that grant.
func Do[T any](
	ctx context.Context,
	s *Scheduler,
	r Request, //nolint:gocritic // the signature is the contract's
	join string,
	fn func(context.Context) (T, error),
) (T, error) {
	if join == "" {
		return doPlain(ctx, s, &r, fn)
	}
	var zero T
	s.lockFor(r.Group)
	if err := s.refuse(ctx, &r); err != nil {
		s.unlock()
		return zero, err
	}
	if ng := s.nestedUnder(ctx, &r); ng != nil {
		s.unlock()
		return runUnder(ng, fn)
	}
	key := joinKey{group: r.Group, join: join, typ: (*T)(nil)}
	now := s.clock.Now()
	var w *Grant
	var c *caller
	if w = s.joins[key]; w != nil && w.state != gDone && len(w.members) > 0 {
		c = s.addMember(ctx, w, &r, now)
	} else {
		w, c = s.newShared(ctx, key, &r, &call[T]{fn: fn, done: make(chan struct{})}, now)
	}
	cl, ok := w.runner.(*call[T])
	s.tr.accepted(ctx, w)
	s.unlock()
	if !ok { // cannot happen: the key holds the type of the result
		return zero, ErrInvalidRequest
	}
	return awaitCall(ctx, w, c, cl)
}

// doPlain runs fn under a grant of its own.
func doPlain[T any](ctx context.Context, s *Scheduler, r *Request, fn func(context.Context) (T, error)) (T, error) {
	gr, err := s.Acquire(ctx, *r)
	if err != nil {
		var zero T
		return zero, err
	}
	return runUnder(gr, fn)
}

// runUnder runs fn under a grant and ends the grant, also when fn panics.
func runUnder[T any](gr *Grant, fn func(context.Context) (T, error)) (T, error) {
	defer gr.doneAuto()
	return fn(gr.Context())
}

// newShared queues new shared work with its first caller. The caller holds the lock.
func (s *Scheduler) newShared(
	ctx context.Context,
	key joinKey,
	r *Request,
	run runner,
	now time.Time,
) (*Grant, *caller) {
	g := s.group(r.Group)
	w := s.newGrant(ctx, g, r, now)
	c := &w.c0
	c.wake = make(chan struct{})
	w.members = []*caller{c}
	w.runner, w.jkey, w.joined = run, key, true
	w.refreshClass(now)
	s.joins[key] = w
	g.enqueue(w, now)
	s.trackRes(w)
	s.dispatch(g, now)
	if w.state == gWaiting {
		s.armLimit(w, c, now)
	}
	return w, c
}

// addMember adds a caller to shared work that is queued or runs. A caller of
// a higher class raises the work. The caller holds the lock.
func (s *Scheduler) addMember(ctx context.Context, w *Grant, r *Request, now time.Time) *caller {
	c := new(caller)
	*c = s.newCaller(ctx, r, now)
	c.wake = make(chan struct{})
	w.members = append(w.members, c)
	s.tr.joined(ctx, w)
	if w.state == gWaiting {
		s.trackRes(w)
		s.armLimit(w, c, now)
		s.requeue(w, now)
		s.dispatch(w.g, now)
		return c
	}
	if cl, _ := s.callerClass(c, now); cl < w.class {
		s.raise(w, cl)
	}
	return c
}

// removeMember takes a caller out of the list of the callers of shared work.
func (w *Grant) removeMember(c *caller) {
	for i, x := range w.members {
		if x == c {
			w.members = append(w.members[:i], w.members[i+1:]...)
			return
		}
	}
}

// awaitCall waits for the result of shared work for one caller.
func awaitCall[T any](ctx context.Context, w *Grant, c *caller, cl *call[T]) (T, error) {
	var zero T
	select {
	case <-cl.done:
		return cl.result()
	case <-c.wake:
		return zero, c.err
	case <-ctx.Done():
	}
	s := w.s
	s.mu.Lock()
	select {
	case <-cl.done:
		s.unlock()
		return cl.result()
	default:
	}
	if c.left {
		s.unlock()
		return zero, c.err
	}
	if w.state == gDone { // the function has returned: its result is on the way, not chance's to drop
		s.unlock()
		<-cl.done
		return cl.result()
	}
	err := s.leaveShared(w, c, ctx.Err())
	s.unlock()
	return zero, err
}

// leaveShared takes a caller whose context ended out of shared work. The
// caller holds the lock.
func (s *Scheduler) leaveShared(w *Grant, c *caller, cause error) error {
	if w.state == gWaiting {
		return s.leaveWaiting(w, c, cause)
	}
	s.tr.failed(c.ctx, w.g.name, cause)
	c.left, c.err = true, cause
	w.removeMember(c)
	if len(w.members) == 0 {
		s.unjoin(w)
		if w.cancel != nil {
			w.cancel(errAbandoned)
		}
	}
	return cause
}

// unjoin takes work out of the table of shared work.
func (s *Scheduler) unjoin(w *Grant) {
	if w.joined && s.joins[w.jkey] == w {
		delete(s.joins, w.jkey)
	}
}

// run runs shared work that was granted a place.
func (c *call[T]) run(w *Grant) {
	returned := false
	defer func() {
		if !returned {
			if p := recover(); p != nil {
				c.panicked = &panicError{value: p, stack: debug.Stack()}
			} else {
				c.goexit = true
			}
		}
		w.doneAuto()
		w.s.mu.Lock()
		w.cancel(ErrDone)
		w.s.unlock()
		close(c.done)
	}()
	c.val, c.err = c.fn(w.Context())
	returned = true
}

// startShared prepares the context of shared work that was granted a place. The caller holds the lock.
func (s *Scheduler) startShared(w *Grant) {
	rt := time.Duration(0)
	for _, m := range w.members {
		s.delTimer(m.ent)
		m.ent = nil
	}
	ctx, cancel := context.WithCancelCause(WithRequest(context.Background(), w.req))
	w.baseCtx, w.cancel = ctx, cancel
	if w.req.RunTimeout > 0 {
		rt = w.req.RunTimeout
	}
	w.req.RunTimeout = rt
}

var errAbandoned = errors.New("linksched: every caller left")
