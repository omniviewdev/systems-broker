package filesystem

import (
	"context"
	"errors"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestObservationWorkFiniteDefaults(t *testing.T) {
	t.Parallel()

	work := newObservationWork(nil)
	limits := work.limits
	if limits.GetMaxEntries() != 2048 || limits.GetMaxStateBytes() != 512<<10 ||
		limits.GetMaxRecords() != 8192 || limits.GetMaxInspections() != 4096 ||
		limits.GetMaxNativeCalls() != 16384 || limits.GetMaxElapsedMs() != 2000 || limits.GetMaxPasses() != 2 {
		t.Fatalf("unexpected finite defaults: %v", limits)
	}
	if work.records != 0 || work.inspections != 0 || work.nativeCalls != 0 {
		t.Fatal("new cycle inherited previous work")
	}
	if err := work.check(t.Context()); err != nil {
		t.Fatalf("new work already expired: %v", err)
	}
}

func TestObservationWorkCountersStopBeforeExceedingLimits(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"record", "inspection", "native-call"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			work := newObservationWork(nil)
			work.deadline = time.Now().Add(time.Hour)
			var charge func(context.Context) error
			var count *uint32
			switch kind {
			case "record":
				work.limits.MaxRecords = 2
				charge, count = work.record, &work.records
			case "inspection":
				work.limits.MaxInspections = 2
				charge, count = work.inspection, &work.inspections
			case "native-call":
				work.limits.MaxNativeCalls = 2
				charge, count = work.nativeCall, &work.nativeCalls
			}
			for range 2 {
				if err := charge(t.Context()); err != nil {
					t.Fatalf("rejected permitted work: %v", err)
				}
			}
			if err := work.check(t.Context()); err != nil {
				t.Fatalf("completed exact budget failed a noncharging check: %v", err)
			}
			requireObservationWorkLimit(t, charge(t.Context()))
			if *count != 2 {
				t.Fatalf("counter crossed finite bound: %d", *count)
			}
			requireObservationWorkLimit(t, charge(t.Context()))
			if *count != 2 {
				t.Fatalf("retry reset or exceeded shared cycle budget: %d", *count)
			}
		})
	}
}

func TestObservationWorkCancellationAndElapsedChecks(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, work := range []*observationWork{nil, newObservationWork(nil)} {
		for _, check := range []func(context.Context) error{work.check, work.nativeCall, work.record, work.inspection} {
			if err := check(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("work did not preserve cancellation: %v", err)
			}
		}
		if work != nil && (work.records != 0 || work.inspections != 0 || work.nativeCalls != 0) {
			t.Fatal("canceled work consumed a counter")
		}
	}

	work := newObservationWork(nil)
	work.deadline = time.Unix(0, 0)
	for _, check := range []func(context.Context) error{work.check, work.nativeCall, work.record, work.inspection} {
		requireObservationWorkLimit(t, check(t.Context()))
	}
	if work.records != 0 || work.inspections != 0 || work.nativeCalls != 0 {
		t.Fatal("expired work consumed a counter")
	}
}

func TestObservationWorkLegacyNilReceiver(t *testing.T) {
	t.Parallel()

	var work *observationWork
	for _, check := range []func(context.Context) error{work.check, work.nativeCall, work.record, work.inspection} {
		if err := check(t.Context()); err != nil {
			t.Fatalf("legacy native call unexpectedly gained finite reconciliation policy: %v", err)
		}
	}
}

func requireObservationWorkLimit(t *testing.T, err error) {
	t.Helper()
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_RESOURCE_EXHAUSTED {
		t.Fatalf("expected finite work exhaustion, got %v", err)
	}
}
