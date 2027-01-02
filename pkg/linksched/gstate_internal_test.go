package linksched

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// nopTracer is a tracer that records nothing: under a tracer, a step that the table of gstate
// does not have panics.
type nopTracer struct{}

func (nopTracer) granted(context.Context, *Grant)      {}
func (nopTracer) failed(context.Context, Group, error) {}
func (nopTracer) joined(context.Context, *Grant)       {}
func (nopTracer) moved(*Grant, gstate, gstate)         {}
func (nopTracer) chunk(*Grant, int64)                  {}
func (nopTracer) state(Group, State)                   {}
func (nopTracer) heldLong(Group, Class, time.Duration) {}
func (nopTracer) accepted(context.Context, *Grant)     {}
func (nopTracer) done(*Grant, Usage)                   {}
func (nopTracer) parked()                              {}

func TestOnlyTheStepsOfTheTableAreTaken(t *testing.T) {
	t.Parallel()
	legal := map[[2]gstate]bool{
		{gWaiting, gHolding}: true, {gWaiting, gDone}: true,
		{gHolding, gPacing}: true, {gHolding, gQueued}: true, {gHolding, gFreed}: true, {gHolding, gDone}: true,
		{gPacing, gQueued}: true, {gPacing, gHolding}: true, {gPacing, gFreed}: true, {gPacing, gDone}: true,
		{gQueued, gHolding}: true, {gQueued, gFreed}: true, {gQueued, gDone}: true,
		{gFreed, gPacing}: true, {gFreed, gDone}: true,
	}
	for from := gWaiting; from <= gDone; from++ {
		for to := gWaiting; to <= gDone; to++ {
			t.Run(fmt.Sprintf("%d-%d", from, to), func(t *testing.T) {
				t.Parallel()
				for _, traced := range []bool{false, true} {
					checkStep(t, from, to, traced, legal[[2]gstate{from, to}])
				}
			})
		}
	}
}

func checkStep(t *testing.T, from, to gstate, traced, ok bool) {
	t.Helper()
	s := &Scheduler{tr: noTrace{}}
	if traced {
		s.tr = nopTracer{}
	}
	w := &Grant{state: from, g: &group{}}
	panicked := true
	func() {
		defer func() { _ = recover() }()
		s.move(w, to)
		panicked = false
	}()
	switch {
	case ok && (panicked || w.state != to):
		t.Fatalf("a legal step was refused (traced %v)", traced)
	case !ok && traced && !panicked:
		t.Fatal("an illegal step did not panic under a test")
	case !ok && w.state != from:
		t.Fatalf("an illegal step was taken (traced %v)", traced)
	}
}
