package packageowner

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (s *service) getJob(request *v1.PackageJobGetRequest) (*v1.PackageJobReceipt, error) {
	var record *jobRecord
	var err error
	switch lookup := request.GetLookup().(type) {
	case *v1.PackageJobGetRequest_Ref:
		if err = s.matchOwner(lookup.Ref.GetOwnerId(), lookup.Ref.GetStoreEpoch()); err != nil {
			return nil, err
		}
		record, err = s.store.readJob(lookup.Ref.GetJobId())
	case *v1.PackageJobGetRequest_Key:
		record, err = s.store.findAttempt(attemptDigest(lookup.Key.GetAttemptToken()))
		if err == nil &&
			(record.Receipt.GetIntentDigest() != lookup.Key.GetIntentDigest() || record.Receipt.GetAuthenticatedActor() != s.actor) {
			return nil, extension.Status(
				v1.Code_INVALID_ARGUMENT,
				"owner-issued attempt lookup does not match its exact intent digest and authenticated actor",
			)
		}
	default:
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"exact job reference or owner-issued token and intent digest is required",
		)
	}
	if err != nil {
		return nil, err
	}
	record, err = s.reconcileJob(record)
	if err != nil {
		return nil, err
	}
	return cloneReceipt(record.Receipt), nil
}

func (s *service) listJobs(request *v1.PackageJobsListRequest, budget int) (*v1.PackageJobsPage, error) {
	if err := s.matchOwner(request.GetOwnerId(), request.GetStoreEpoch()); err != nil {
		return nil, err
	}
	records, err := s.reconcileJobs()
	if err != nil {
		return nil, err
	}
	slices.SortFunc(records, func(a, b *jobRecord) int {
		if a.Receipt.GetCreatedUnixNano() > b.Receipt.GetCreatedUnixNano() {
			return -1
		}
		if a.Receipt.GetCreatedUnixNano() < b.Receipt.GetCreatedUnixNano() {
			return 1
		}
		return strings.Compare(a.Receipt.GetRef().GetJobId(), b.Receipt.GetRef().GetJobId())
	})
	filtered := records[:0]
	generationHash := sha256.New()
	for _, record := range records {
		if request.GetProviderInstanceId() != "" &&
			record.Receipt.GetIdentity().GetProviderInstanceId() != request.GetProviderInstanceId() {
			continue
		}
		filtered = append(filtered, record)
		_, _ = generationHash.Write([]byte(record.Receipt.GetRef().GetJobId()))
		var sequence [8]byte
		binary.BigEndian.PutUint64(sequence[:], record.Receipt.GetSequence())
		_, _ = generationHash.Write(sequence[:])
	}
	generation := binary.BigEndian.Uint64(generationHash.Sum(nil)[:8])
	pageSize := ownerPageSize(request.GetPageSize())
	scope := "jobs\x00" + request.GetOwnerId() + "\x00" + request.GetStoreEpoch() + "\x00" + request.GetProviderInstanceId()
	offset, err := s.readPageCursor(request.GetCursor(), scope, generation, "", pageSize)
	if err != nil {
		return nil, err
	}
	if uint64(offset) > uint64(len(filtered)) {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "retained job cursor offset is invalid")
	}
	page := &v1.PackageJobsPage{Owner: s.identity()}
	used := proto.Size(page) + ownerResultWrapperBytes + ownerPageCursorReserveBytes
	for index := offset; int(index) < len(filtered); index++ {
		receipt := filtered[index].Receipt
		entryBytes := protowire.SizeTag(ownerPageEntryFieldNumber) + protowire.SizeBytes(proto.Size(receipt))
		if len(page.GetJobs()) == int(pageSize) || entryBytes > budget-used {
			if len(page.GetJobs()) == 0 {
				return nil, extension.Status(
					v1.Code_RESOURCE_EXHAUSTED,
					"one complete durable job receipt does not fit the response budget",
				)
			}
			page.NextCursor = s.makePageCursor(scope, generation, index, "", pageSize)
			break
		}
		page.Jobs = append(page.GetJobs(), cloneReceipt(receipt))
		used += entryBytes
	}
	if used > budget {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"durable owner identity does not fit the response budget",
		)
	}
	return page, nil
}

func (s *service) matchOwner(ownerID, epoch string) error {
	owner := s.identity()
	if owner.GetOwnerId() != ownerID || owner.GetStoreEpoch() != epoch {
		return extension.Status(v1.Code_STALE_IDENTITY, "job lookup belongs to another persistent owner or store epoch")
	}
	return nil
}

func (s *service) reconcileJobs() ([]*jobRecord, error) {
	records, err := s.store.listJobs()
	if err != nil {
		return nil, err
	}
	for index, record := range records {
		records[index], err = s.reconcileJob(record)
		if err != nil {
			return nil, err
		}
	}
	return records, nil
}

func (s *service) reconcileJob(record *jobRecord) (*jobRecord, error) {
	if record != nil && record.StorageQuarantined {
		return record, nil
	}
	if !ownerJobUnresolved(record) {
		return record, nil
	}
	s.mu.Lock()
	_, preparing := s.preparing[record.Receipt.GetRef().GetJobId()]
	s.mu.Unlock()
	if preparing {
		return s.store.readJob(record.Receipt.GetRef().GetJobId())
	}
	// Only durable actual no-start or wait-and-drain proof can release a barrier.
	// A PID absence, context expiry, or socket file is never settlement evidence.
	if storeSettled(record) && record.Receipt.GetActiveBarrier() {
		return s.releaseSettledBarrier(record)
	}
	if probeWorker(record) == nil {
		return s.store.readJob(record.Receipt.GetRef().GetJobId())
	}
	if storeNativeSettled(record) {
		return s.recoverVerificationOnly(record)
	}
	return s.markContinuityLost(
		record,
		"Authenticated worker continuity was lost; native submission or effects may have occurred, the prefix remains blocked, and automatic replay is forbidden",
	)
}

func (s *service) releaseSettledBarrier(record *jobRecord) (*jobRecord, error) {
	if !record.Receipt.GetActiveBarrier() {
		return record, nil
	}
	if err := s.store.clearPrefix(record); err != nil {
		latest, readErr := s.store.readJob(record.Receipt.GetRef().GetJobId())
		if readErr == nil && storeSettled(latest) && !latest.Receipt.GetActiveBarrier() {
			return latest, nil
		}
		return nil, err
	}
	return s.store.readJob(record.Receipt.GetRef().GetJobId())
}

func (s *service) recoverVerificationOnly(record *jobRecord) (*jobRecord, error) {
	settled, err := s.store.updateJob(record.Receipt.GetRef().GetJobId(), func(current *jobRecord) error {
		if !storeNativeSettled(current) {
			return extension.Status(
				v1.Code_STALE_IDENTITY,
				"durable native wait and drainage evidence changed during verification recovery",
			)
		}
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
		if current.Receipt.EndedUnixNano == nil {
			ended := time.Now().UnixNano()
			current.Receipt.EndedUnixNano = &ended
		}
		if current.Receipt.GetVerification() == nil {
			current.Receipt.Verification = &v1.PackageTargetVerification{}
		}
		switch current.Receipt.GetVerification().GetStatus() {
		case v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNSPECIFIED,
			v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_RUN,
			v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE:
			current.Receipt.GetVerification().Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE
			current.Receipt.GetVerification().Reason = "Native completion and pipe drainage are durable, but independent requested-target verification lost worker continuity"
		case v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_VERIFIED,
			v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED,
			v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNAVAILABLE:
			// Preserve already collected independent verification evidence.
		}
		current.Receipt.RecoveryReason = "Native wait and actual pipe drainage were durably proven before worker continuity was lost; no native operation was replayed"
		current.Receipt.ContinuingEffectsUnknown = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.releaseSettledBarrier(settled)
}

func (s *service) markContinuityLost(record *jobRecord, reason string) (*jobRecord, error) {
	if record.StorageQuarantined {
		return record, nil
	}
	return s.store.updateJob(record.Receipt.GetRef().GetJobId(), func(current *jobRecord) error {
		if storeSettled(current) || !sameContinuityObservation(current, record) {
			return storeJobUnchangedError{}
		}
		recoveryReason := reason
		if strings.HasPrefix(current.Receipt.GetRecoveryReason(), workerStartupDiagnosticPrefix) {
			recoveryReason = current.Receipt.GetRecoveryReason()
		}
		if current.Receipt.GetPhase() == v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE &&
			current.Receipt.GetContinuingEffectsUnknown() && current.Receipt.GetAmbiguityReason() == reason &&
			current.Receipt.GetRecoveryReason() == recoveryReason {
			return storeJobUnchangedError{}
		}
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE
		// Preserve positive submission and exit evidence. Only an earlier claim of
		// non-submission becomes ambiguous when worker ownership cannot be proved.
		if current.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED {
			current.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED
		}
		if current.Receipt.GetNativeResult() == nil {
			current.Receipt.NativeResult = &v1.PackageNativeResult{}
		}
		if !current.Receipt.GetNativeResult().GetExited() {
			current.Receipt.GetNativeResult().Outcome = v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE
		}
		if current.Receipt.GetVerification() == nil {
			current.Receipt.Verification = &v1.PackageTargetVerification{}
		}
		if current.Receipt.GetVerification().
			GetStatus() ==
			v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_RUN ||
			current.Receipt.GetVerification().
				GetStatus() ==
				v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNSPECIFIED {
			current.Receipt.GetVerification().Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE
			current.Receipt.GetVerification().Reason = "Fresh requested-target verification did not complete under proven worker continuity"
		}
		current.Receipt.AmbiguityReason, current.Receipt.RecoveryReason = reason, recoveryReason
		current.Receipt.ContinuingEffectsUnknown = true
		current.Receipt.Cancellation = v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_TOO_LATE
		return nil
	})
}

func sameContinuityObservation(current, observed *jobRecord) bool {
	return current.Receipt.GetSequence() == observed.Receipt.GetSequence() &&
		current.Worker == observed.Worker && current.WorkerNonce == observed.WorkerNonce &&
		current.WorkerSocket == observed.WorkerSocket && current.FenceGeneration == observed.FenceGeneration
}
