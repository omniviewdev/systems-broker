package filesystem

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/filesystemstate"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	reconciliationContractVersion = 2
	reconciliationWorkerLimit     = 2
	reconciliationMemoryLimit     = observationStreamLimit * (2*observationWorkMaxStateBytes + filesystemstate.WorkBytes)
)

type reconciliationConfiguration struct {
	limits *v1.FilesystemReconciliationLimits
}

// Version-one invalidations use an empty configuration; only version two sets finite limits.
func normalizedReconciliation(request *v1.FilesystemObserveRequest) (reconciliationConfiguration, error) {
	if request == nil {
		return reconciliationConfiguration{}, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"filesystem observation request is required",
		)
	}
	options := request.GetReconciliation()
	switch request.GetContractVersion() {
	case observationContractVersion:
		if options != nil {
			return reconciliationConfiguration{}, extension.Status(
				v1.Code_INVALID_ARGUMENT,
				"version 1 observations cannot request reconciliation",
			)
		}
		return reconciliationConfiguration{}, nil
	case reconciliationContractVersion:
		if options == nil || len(options.ProtoReflect().GetUnknown()) != 0 ||
			options.GetProjection() != v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES {
			return reconciliationConfiguration{}, extension.Status(
				v1.Code_INVALID_ARGUMENT,
				"version 2 requires the names and types reconciliation projection",
			)
		}
	default:
		return reconciliationConfiguration{}, extension.Status(
			v1.Code_UNSUPPORTED,
			"filesystem observation requires contract version 1 or 2",
		)
	}
	values := [...]uint32{
		options.GetMaxEntries(), options.GetMaxStateBytes(), options.GetMaxRecords(), options.GetMaxInspections(),
		options.GetMaxNativeCalls(), options.GetMaxElapsedMs(), options.GetMaxPasses(),
	}
	bounds := [...]uint32{
		observationWorkMaxEntries,
		observationWorkMaxStateBytes,
		observationWorkMaxRecords,
		observationWorkMaxInspections,
		observationWorkMaxNativeCalls,
		observationWorkMaxElapsedMS,
		observationWorkMaxPasses,
	}
	for index, value := range values {
		if value > bounds[index] {
			return reconciliationConfiguration{}, extension.Status(
				v1.Code_INVALID_ARGUMENT,
				"filesystem reconciliation limits cannot exceed hard bounds",
			)
		}
		if value == 0 {
			values[index] = bounds[index]
		}
	}
	return reconciliationConfiguration{
		limits: &v1.FilesystemReconciliationLimits{
			MaxEntries: values[0], MaxStateBytes: values[1], MaxRecords: values[2], MaxInspections: values[3],
			MaxNativeCalls: values[4], MaxElapsedMs: values[5], MaxPasses: values[6],
		},
	}, nil
}

// Each source has one controller, so at most one admission waiter per source exists.
// Unary completion only signals this shared, coalesced channel; it allocates no waiters.
func (s *Service) acquireReconciliationWorker(ctx context.Context) error {
	waiting := false
	defer func() {
		if waiting {
			s.mu.Lock()
			s.reconciliationWaiters--
			s.signalWorkerLocked()
			s.mu.Unlock()
		}
	}()
	for {
		s.mu.Lock()
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return err
		}
		if s.closed || s.ctx.Err() != nil {
			s.mu.Unlock()
			return extension.Status(v1.Code_CANCELLED, "filesystem service is closed")
		}
		if s.reconciliationWorkers < reconciliationWorkerLimit && s.activeWorkers < nativeWorkerLimit &&
			s.descriptors+nativeWorkerDescriptors <= s.descriptorLimit {
			if err := s.admitLocked(); err != nil {
				s.mu.Unlock()
				return err
			}
			s.reconciliationWorkers++
			s.signalWorkerLocked()
			s.mu.Unlock()
			return nil
		}
		if !waiting {
			s.reconciliationWaiters++
			waiting = true
		}
		wake := s.workerWake
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		}
	}
}

func (s *Service) releaseReconciliationWorker() {
	s.mu.Lock()
	s.reconciliationWorkers--
	s.activeWorkers--
	s.descriptors -= nativeWorkerDescriptors
	s.signalWorkerLocked()
	s.mu.Unlock()
	s.workers.Done()
}

func (s *Service) signalWorkerLocked() {
	if s.workerWake == nil || s.closed || s.reconciliationWorkers >= reconciliationWorkerLimit ||
		s.activeWorkers >= nativeWorkerLimit || s.descriptors+nativeWorkerDescriptors > s.descriptorLimit {
		return
	}
	select {
	case s.workerWake <- struct{}{}:
	default:
	}
}
