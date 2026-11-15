package filesystem

import (
	"context"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	observationWorkMaxEntries     = 2048
	observationWorkMaxStateBytes  = 512 << 10
	observationWorkMaxRecords     = 8192
	observationWorkMaxInspections = 4096
	observationWorkMaxNativeCalls = 16384
	observationWorkMaxElapsedMS   = 2000
	observationWorkMaxPasses      = 2
)

// observationWork belongs to one reconciliation cycle, including every pass.
// Only the admitted controller uses it; native notification pumps never do.
// A nil work pointer preserves the unbounded version-one native reader API.
// Cleanup must not consult work: descriptors remain owned until close finishes.
type observationWork struct {
	limits      *v1.FilesystemReconciliationLimits
	deadline    time.Time
	records     uint32
	inspections uint32
	nativeCalls uint32
}

// newObservationWork accepts the controller's already-normalized limits.
// A nil limits argument selects the finite hard bounds, not unlimited work.
func newObservationWork(limits *v1.FilesystemReconciliationLimits) *observationWork {
	if limits == nil {
		limits = &v1.FilesystemReconciliationLimits{
			MaxEntries:     observationWorkMaxEntries,
			MaxStateBytes:  observationWorkMaxStateBytes,
			MaxRecords:     observationWorkMaxRecords,
			MaxInspections: observationWorkMaxInspections,
			MaxNativeCalls: observationWorkMaxNativeCalls,
			MaxElapsedMs:   observationWorkMaxElapsedMS,
			MaxPasses:      observationWorkMaxPasses,
		}
	}
	return &observationWork{
		limits:   limits,
		deadline: time.Now().Add(time.Duration(limits.GetMaxElapsedMs()) * time.Millisecond),
	}
}

func (work *observationWork) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if work != nil && !time.Now().Before(work.deadline) {
		return observationWorkExhausted()
	}
	return nil
}

func (work *observationWork) nativeCall(ctx context.Context) error {
	if err := work.check(ctx); err != nil {
		return err
	}
	if work == nil {
		return nil
	}
	if work.nativeCalls >= work.limits.GetMaxNativeCalls() {
		return observationWorkExhausted()
	}
	work.nativeCalls++
	return nil
}

func (work *observationWork) record(ctx context.Context) error {
	if err := work.check(ctx); err != nil {
		return err
	}
	if work == nil {
		return nil
	}
	if work.records >= work.limits.GetMaxRecords() {
		return observationWorkExhausted()
	}
	work.records++
	return nil
}

func (work *observationWork) inspection(ctx context.Context) error {
	if err := work.check(ctx); err != nil {
		return err
	}
	if work == nil {
		return nil
	}
	if work.inspections >= work.limits.GetMaxInspections() {
		return observationWorkExhausted()
	}
	work.inspections++
	return nil
}

func observationWorkExhausted() error {
	return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem reconciliation work limit exceeded")
}
