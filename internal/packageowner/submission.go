package packageowner

import (
	"context"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (s *service) submitUpgrade(request *v1.PackageUpgradeSubmitRequest, budget int) (*v1.PackageJobReceipt, error) {
	admission, err := s.admitUpgrade(request, budget)
	if err != nil {
		return nil, err
	}
	if admission.existing {
		if err = s.matchAdmission(admission.record, request); err != nil {
			return nil, err
		}
		current, reconcileErr := s.reconcileJob(admission.record)
		if reconcileErr != nil {
			return nil, reconcileErr
		}
		return cloneReceipt(current.Receipt), nil
	}
	jobID := admission.record.Receipt.GetRef().GetJobId()
	defer s.finishPreparation(jobID)
	return s.launchAdmittedUpgrade(admission.record, admission.provider)
}

func (s *service) finishPreparation(jobID string) {
	s.mu.Lock()
	delete(s.preparing, jobID)
	s.mu.Unlock()
}

func (s *service) launchAdmittedUpgrade(record *jobRecord, provider *nativeProvider) (*v1.PackageJobReceipt, error) {
	jobID := record.Receipt.GetRef().GetJobId()
	fence, err := s.store.claimPrefix(&record.Selection.Identity, jobID)
	if err != nil {
		return s.settleUnstarted(
			jobID, "Native prefix reservation failed before worker launch; no native submission occurred",
		)
	}
	defer fence.Close()
	record, err = s.store.updateJob(jobID, func(current *jobRecord) error {
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_PREPARING
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Writes detach from client/listener contexts after durable admission. This finite
	// disk-only identity check is not native execution and cannot cancel a native write.
	work, cancel := context.WithTimeout(context.Background(), ownerQueryTimeout)
	identity, validationErr := provider.engine.Revalidate(work)
	cancel()
	if validationErr != nil || identity != record.Selection.Identity {
		return s.settleUnstarted(
			jobID,
			"Enrolled native code, configuration, prefix, or credentials changed before worker launch; no native submission occurred",
		)
	}
	// Intent, bootstrap secret, exact selection, configuration and barrier generation
	// are durable before this detached typed worker can exist.
	record, err = s.store.readJob(jobID)
	if err != nil {
		return nil, err
	}
	if record.StorageQuarantined {
		return cloneReceipt(record.Receipt), nil
	}
	started, launchErr := s.launchWorker(record, fence)
	if !started {
		return s.settleUnstarted(jobID, "Typed worker did not start; no native submission occurred")
	}
	return s.startedWorkerReceipt(jobID, launchErr)
}

func (s *service) startedWorkerReceipt(jobID string, launchErr error) (*v1.PackageJobReceipt, error) {
	latest, err := s.store.readJob(jobID)
	if err != nil {
		return nil, err
	}
	if latest.StorageQuarantined {
		return cloneReceipt(latest.Receipt), nil
	}
	if launchErr != nil && probeWorker(latest) != nil {
		reason := workerStartupDiagnostic(launchErr)
		if reason == "" {
			reason = "Typed worker readiness or authenticated continuity was not established after launch"
		}
		latest, err = s.markContinuityLost(latest, reason)
		if err != nil {
			return nil, err
		}
	}
	return cloneReceipt(latest.Receipt), nil
}

func (s *service) matchAdmission(record *jobRecord, request *v1.PackageUpgradeSubmitRequest) error {
	if record == nil || record.Receipt == nil ||
		record.Receipt.GetAttemptTokenDigest() != attemptDigest(request.GetAttemptToken()) ||
		record.Receipt.GetIntentDigest() != request.GetIntentDigest() || record.Receipt.GetAuthenticatedActor() != s.actor {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"existing owner-issued attempt is bound to another exact intent or authenticated actor",
		)
	}
	if record.StorageQuarantined && record.Proposal == nil {
		return extension.Status(
			v1.Code_DATA_GAP,
			"exact stored approval evidence is unavailable; use read-only job lookup with this attempt token and intent digest; native replay is forbidden",
		)
	}
	if record.Proposal == nil || record.Proposal.GetProposalId() != request.GetProposalId() ||
		record.Proposal.GetIntentDigest() != request.GetIntentDigest() || record.Proposal.GetAttemptToken() != request.GetAttemptToken() ||
		record.Proposal.GetRequiredConfirmationPhrase() != request.GetApprovalPhrase() || record.Proposal.GetAuthenticatedActor() != s.actor {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"existing owner-issued attempt is bound to another exact proposal, intent, phrase, or authenticated actor",
		)
	}
	return nil
}

func (s *service) settleUnstarted(jobID, reason string) (*v1.PackageJobReceipt, error) {
	record, err := s.store.updateJob(jobID, func(current *jobRecord) error {
		if current.Worker.PID != 0 ||
			current.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED ||
			current.Receipt.GetNativeResult().GetStarted() {
			return extension.Status(
				v1.Code_STALE_IDENTITY,
				"worker or native submission continuity changed; safe non-submission cannot be asserted",
			)
		}
		ended := time.Now().UnixNano()
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
		current.Receipt.EndedUnixNano = &ended
		current.Receipt.NativeResult = &v1.PackageNativeResult{
			Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_NOT_STARTED,
		}
		current.Receipt.Output = &v1.PackageJobOutput{Complete: true}
		current.Receipt.RecoveryReason = reason
		current.NativeWaitComplete, current.NativeDrainComplete = true, true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if record.Receipt.GetActiveBarrier() {
		if err = s.store.clearPrefix(record); err != nil {
			return nil, err
		}
		record, err = s.store.readJob(jobID)
		if err != nil {
			return nil, err
		}
	}
	return cloneReceipt(record.Receipt), nil
}

func cloneReceipt(receipt *v1.PackageJobReceipt) *v1.PackageJobReceipt {
	return proto.CloneOf(receipt)
}

func ownerJobUnresolved(record *jobRecord) bool {
	return record != nil && record.Receipt != nil &&
		(record.Receipt.GetActiveBarrier() || !storeSettled(record))
}
