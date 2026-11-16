package packageowner

import (
	"errors"
	"fmt"
	"os"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const storeJournalReserve = "journal.reserve"

type storeJournalKind string

const (
	storeJournalCreate storeJournalKind = "create"
	storeJournalUpdate storeJournalKind = "update"
	storeJournalRetire storeJournalKind = "retire"
	storeJournalEnroll storeJournalKind = "enroll"
)

// The journal contains bounded typed intent, never a native command or replay instruction.
type storeJournal struct {
	Version     uint32            `json:"version"`
	Kind        storeJournalKind  `json:"kind"`
	Before      *storeJobIndex    `json:"before,omitempty"`
	After       *storeJobIndex    `json:"after,omitempty"`
	Receipt     []byte            `json:"receipt,omitempty"`
	Proposal    []byte            `json:"proposal,omitempty"`
	Prefix      *storePrefixIndex `json:"prefix,omitempty"`
	ExpiryFloor int64             `json:"expiry_floor"`
}

type storeDurabilityError struct {
	cause error
}

func (failure *storeDurabilityError) Error() string {
	return "package owner durable storage failed: " + failure.cause.Error()
}

func (failure *storeDurabilityError) Unwrap() error {
	return failure.cause
}

func (s *store) jobJournal(
	kind storeJournalKind, before *storeJobIndex, record *jobRecord, slot uint8,
) (*storeJournal, error) {
	after := storeIndexFor(record, slot)
	receipt := s.quarantinedJob(&after, record.Receipt, record.Proposal).Receipt
	content, err := proto.MarshalOptions{Deterministic: true}.Marshal(receipt)
	if err != nil {
		return nil, fmt.Errorf("encode typed package recovery receipt: %w", err)
	}

	proposal, err := proto.MarshalOptions{Deterministic: true}.Marshal(record.Proposal)
	if err != nil {
		return nil, fmt.Errorf("encode immutable package recovery proposal: %w", err)
	}

	return &storeJournal{
		Version: storeFormatVersion, Kind: kind, Before: before, After: &after, Receipt: content, Proposal: proposal,
	}, nil
}

func (s *store) readRawJob(id string, slot uint8) (*jobRecord, error) {
	content, err := storeReadAt(s.root, storeJobFilename(id, slot))
	if err != nil {
		return nil, err
	}

	record, err := s.decodeJob(id, content)
	if err != nil {
		return nil, err
	}

	if record.Receipt.GetRef().GetJobId() != id {
		return nil, errors.New("authenticated private job core has a different job ID")
	}

	return record, nil
}

func storeSameBinding(left, right *storeJobIndex) bool {
	return left.ID == right.ID && left.AttemptDigest == right.AttemptDigest &&
		left.IntentDigest == right.IntentDigest && left.Actor == right.Actor &&
		left.Provider == right.Provider && left.Expires == right.Expires
}

func (s *store) quarantinedJob(
	index *storeJobIndex, prior *v1.PackageJobReceipt, proposal *v1.PackageUpgradeProposal,
) *jobRecord {
	identity := &v1.PackageExecutionIdentity{Owner: s.ownerIdentityLocked(), ProviderInstanceId: index.Provider}
	var selection *v1.PackageUpdateRef
	var created int64
	var quality v1.PackageEffectEnvelopeQuality
	if prior != nil {
		if prior.GetIdentity() != nil {
			identity = proto.CloneOf(prior.GetIdentity())
		}
		if prior.GetSelection() != nil {
			selection = proto.CloneOf(prior.GetSelection())
		}
		created = prior.GetCreatedUnixNano()
		quality = prior.GetEffectEnvelopeQuality()
	}

	receipt := &v1.PackageJobReceipt{
		Ref: &v1.PackageJobRef{
			OwnerId:    s.metadata.OwnerID,
			StoreEpoch: s.metadata.Epoch,
			JobId:      index.ID,
		},
		Identity:                    identity,
		Selection:                   selection,
		IntentDigest:                index.IntentDigest,
		AttemptTokenDigest:          index.AttemptDigest,
		AuthenticatedActor:          index.Actor,
		AttemptTokenExpiresUnixNano: index.Expires,
		Sequence:                    index.Sequence,
		CreatedUnixNano:             created,
		Phase:                       v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE,
		Submission:                  v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED,
		NativeResult: &v1.PackageNativeResult{
			Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE,
		},
		Verification: &v1.PackageTargetVerification{
			Status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE,
		},
		Output:                   &v1.PackageJobOutput{},
		Cancellation:             v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_UNSUPPORTED,
		AmbiguityReason:          "Private job storage is incomplete or corrupt; native effects remain indeterminate.",
		RecoveryReason:           "Storage quarantine retains this attempt binding and never authorizes native replay.",
		EffectEnvelopeQuality:    quality,
		ContinuingEffectsUnknown: true,
		ActiveBarrier:            true,
		StorageQuarantined:       true,
	}
	var retained *v1.PackageUpgradeProposal
	if proposal != nil {
		retained = proto.CloneOf(proposal)
	}

	return &jobRecord{
		Receipt:            receipt,
		Proposal:           retained,
		FenceGeneration:    index.FenceGeneration,
		StorageQuarantined: true,
		ownerStore:         s,
	}
}

func (s *store) ownerIdentityLocked() *v1.PackageOwnerIdentity {
	return &v1.PackageOwnerIdentity{
		OwnerId: s.metadata.OwnerID, StoreEpoch: s.metadata.Epoch,
		Authentication: v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID,
	}
}

// Recovery runs only under the central registry flock. It cannot call a native adapter.
func (s *store) recoverJournal() error {
	content, err := storeReadAt(s.root, storeTransaction)
	if errors.Is(err, os.ErrNotExist) {
		return storeEnsureReservedAt(s.root, storeJournalReserve)
	}

	if err != nil {
		return s.quarantineUnknownJournal()
	}

	var journal storeJournal
	if err = s.unseal("journal", content, &journal); err != nil {
		return s.quarantineUnknownJournal()
	}
	if err = storeValidateJournal(&journal); err != nil {
		return s.quarantineUnknownJournal()
	}

	if err = storeEnsureReservedAt(s.root, storeMetadataReserve); err != nil {
		return s.storageFailure(err)
	}

	switch journal.Kind {
	case storeJournalCreate, storeJournalUpdate:
		return s.recoverJobJournal(&journal)
	case storeJournalRetire:
		return s.recoverRetirement(&journal)
	case storeJournalEnroll:
		return s.recoverEnrollment(&journal)
	default:
		return s.quarantineUnknownJournal()
	}
}

func storeValidateJournal(journal *storeJournal) error {
	if journal.Version != storeFormatVersion {
		return errors.New("unsupported package owner journal version")
	}

	for _, index := range []*storeJobIndex{journal.Before, journal.After} {
		if index == nil {
			continue
		}
		if !storeValidID(index.ID) || !storeValidDigest(index.AttemptDigest) ||
			!storeAttemptBindingValid(index.IntentDigest, index.Actor, index.Provider) ||
			index.Expires <= 0 || index.Sequence == 0 || index.Slot >= storeJobSlots {
			return errors.New("package owner journal has an invalid typed attempt binding")
		}
	}

	switch journal.Kind {
	case storeJournalCreate:
		if journal.Before == nil && journal.After != nil && journal.Prefix == nil {
			return nil
		}
	case storeJournalUpdate:
		if journal.Before != nil && journal.After != nil && journal.Prefix == nil &&
			storeSameBinding(journal.Before, journal.After) && journal.After.Sequence > journal.Before.Sequence {
			return nil
		}
	case storeJournalRetire:
		if journal.Before != nil && journal.After == nil && journal.Prefix == nil &&
			journal.ExpiryFloor >= journal.Before.Expires {
			return nil
		}
	case storeJournalEnroll:
		if journal.Before == nil && journal.After == nil && journal.Prefix != nil {
			return nil
		}
	default:
	}

	return errors.New("package owner journal has an invalid typed transition")
}

func (s *store) recoverJobJournal(journal *storeJournal) error {
	position, err := s.recoveryPosition(journal.After)
	if err != nil {
		return s.quarantineUnknownJournal()
	}

	record, slot := s.recoveryCandidate(journal)
	if journal.After.Quarantined || record == nil {
		return s.recoverQuarantinedJournal(journal, position)
	}

	if record.Receipt.GetSequence() < journal.After.Sequence && !storeNativeSettled(record) {
		storeRecoverInterruptedCore(record, journal.After)
	}

	return s.finishJobRecovery(journal, position, record, slot)
}

func (s *store) recoveryPosition(after *storeJobIndex) (int, error) {
	position := -1
	for index := range s.metadata.Jobs {
		retained := &s.metadata.Jobs[index]
		if retained.ID != after.ID && retained.AttemptDigest != after.AttemptDigest {
			continue
		}

		if !storeSameBinding(retained, after) {
			return -1, errors.New("interrupted package job conflicts with its durable binding")
		}

		position = index
	}

	if position < 0 && len(s.metadata.Jobs) >= storeMaxJobs {
		return -1, errors.New("interrupted package job exceeds retained capacity")
	}

	return position, nil
}

func (s *store) recoverQuarantinedJournal(journal *storeJournal, position int) error {
	var prior v1.PackageJobReceipt
	if err := proto.Unmarshal(journal.Receipt, &prior); err != nil {
		return s.quarantineUnknownJournal()
	}

	var proposal *v1.PackageUpgradeProposal
	if len(journal.Proposal) != 0 {
		proposal = &v1.PackageUpgradeProposal{}
		if err := proto.Unmarshal(journal.Proposal, proposal); err != nil {
			return s.quarantineUnknownJournal()
		}
	}

	record := s.quarantinedJob(journal.After, &prior, proposal)
	return s.finishJobRecovery(journal, position, record, journal.After.Slot)
}

func storeRecoverInterruptedCore(record *jobRecord, after *storeJobIndex) {
	// A partly written transition cannot downgrade a possible native submission to NOT_SUBMITTED.
	record.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE
	if record.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED {
		record.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED
		if !record.Receipt.GetNativeResult().GetStarted() {
			record.Receipt.NativeResult = &v1.PackageNativeResult{
				Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE,
			}
		}
	}

	record.Receipt.RecoveryReason = "Recovered an interrupted private job transition; native work was not replayed."
	record.Receipt.ActiveBarrier = record.Receipt.GetActiveBarrier() || after.ActiveBarrier
	record.FenceGeneration = max(record.FenceGeneration, after.FenceGeneration)
}

func (s *store) recoveryCandidate(journal *storeJournal) (*jobRecord, uint8) {
	var selected *jobRecord
	var selectedSlot uint8
	for slot := range storeJobSlots {
		record, err := s.readRawJob(journal.After.ID, slot)
		if err != nil || !storeRecordBinding(journal.After, record) {
			continue
		}
		if selected == nil || record.Receipt.GetSequence() > selected.Receipt.GetSequence() {
			selected = record
			selectedSlot = slot
		}
	}

	return selected, selectedSlot
}

func (s *store) finishJobRecovery(journal *storeJournal, position int, record *jobRecord, slot uint8) error {
	if err := s.validateJob(record); err != nil {
		return s.quarantineUnknownJournal()
	}

	sequence := max(s.metadata.Sequence, journal.After.Sequence, record.Receipt.GetSequence())
	record.Receipt.Sequence = sequence
	slot ^= 1
	content, err := s.encodeJob(record)
	if err != nil {
		return err
	}

	// Rebuild only this journal's reserved core, never a missing namespace or store epoch.
	for target := range storeJobSlots {
		if err = storeEnsureReservedAt(s.root, storeJobFilename(journal.After.ID, target)); err != nil {
			return s.quarantineUnwritableJob(journal, position, record)
		}
	}
	if err = storeWriteReservedAt(s.root, storeJobFilename(journal.After.ID, slot), content); err != nil {
		return s.storageFailure(err)
	}
	if err = storeEnsureJobLockAt(
		s.root,
		storeJobLockname(journal.After.ID),
		journal.Kind == storeJournalCreate,
	); err != nil {
		return s.quarantineUnwritableJob(journal, position, record)
	}

	index := storeIndexFor(record, slot)
	next := s.metadataWithRecoveredJob(position, &index)
	return s.commitMetadata(next)
}

func (s *store) metadataWithRecoveredJob(position int, index *storeJobIndex) *storeMetadata {
	next := *s.metadata
	next.Jobs = append([]storeJobIndex(nil), s.metadata.Jobs...)
	if position < 0 {
		next.Jobs = append(next.Jobs, *index)
	} else {
		next.Jobs[position] = *index
	}
	next.Sequence = max(next.Sequence, index.Sequence)
	return &next
}

func (s *store) quarantineUnwritableJob(journal *storeJournal, position int, record *jobRecord) error {
	index := storeIndexFor(record, journal.After.Slot)
	index.Quarantined = true
	next := s.metadataWithRecoveredJob(position, &index)
	return s.commitMetadata(next)
}

func (s *store) recoverRetirement(journal *storeJournal) error {
	next := *s.metadata
	next.Jobs = make([]storeJobIndex, 0, len(s.metadata.Jobs))
	for position := range s.metadata.Jobs {
		index := &s.metadata.Jobs[position]
		if index.ID == journal.Before.ID {
			if !storeSameBinding(index, journal.Before) {
				return s.quarantineUnknownJournal()
			}
			continue
		}
		next.Jobs = append(next.Jobs, *index)
	}
	next.ExpiryFloor = max(next.ExpiryFloor, journal.ExpiryFloor)
	if err := s.writeMetadata(&next); err != nil {
		return err
	}
	for _, name := range []string{
		storeJobFilename(journal.Before.ID, 0), storeJobFilename(journal.Before.ID, 1), storeJobLockname(journal.Before.ID),
	} {
		if err := storeRemoveAt(s.root, name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return s.storageFailure(err)
		}
	}

	return s.finishTransaction(&next)
}

func (s *store) recoverEnrollment(journal *storeJournal) error {
	next := *s.metadata
	next.Prefixes = append([]storePrefixIndex(nil), s.metadata.Prefixes...)
	for _, prefix := range next.Prefixes {
		if prefix.Prefix == journal.Prefix.Prefix {
			if prefix != *journal.Prefix {
				return s.quarantineUnknownJournal()
			}
			return s.commitMetadata(&next)
		}
	}
	if len(next.Prefixes) >= storeMaxPrefixes {
		return s.quarantineUnknownJournal()
	}
	next.Prefixes = append(next.Prefixes, *journal.Prefix)
	if err := s.validateMetadata(&next); err != nil {
		return s.quarantineUnknownJournal()
	}
	return s.commitMetadata(&next)
}

func (s *store) quarantineUnknownJournal() error {
	if err := storeEnsureReservedAt(s.root, storeMetadataReserve); err != nil {
		return s.storageFailure(err)
	}
	next := *s.metadata
	next.AdmissionBlocked = true
	if err := s.reserveOrphanBindings(&next); err != nil {
		return err
	}
	if err := s.writeMetadata(&next); err != nil {
		return err
	}
	if err := storeMoveAt(s.root, storeTransaction, storeJournalReserve); err != nil {
		return s.storageFailure(err)
	}
	if err := storeEnsureReservedAt(s.root, storeJournalReserve); err != nil {
		return s.storageFailure(err)
	}
	if err := storeSyncDirectory(s.root); err != nil {
		return s.storageFailure(err)
	}
	s.metadata = &next
	return nil
}

func storeJobIDForName(name string) (string, bool) {
	if len(name) < 7 || name[:4] != "job-" {
		return "", false
	}

	var id string
	switch {
	case name[len(name)-2:] == ".a", name[len(name)-2:] == ".b":
		id = name[4 : len(name)-2]
	case len(name) > 9 && name[len(name)-5:] == ".lock":
		id = name[4 : len(name)-5]
	default:
		return "", false
	}

	return id, storeValidID(id)
}

func (s *store) reserveOrphanBindings(next *storeMetadata) error {
	names, err := storeNamesAt(s.root, storeMaxFiles)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(next.Jobs))
	attempts := make(map[string]bool, len(next.Jobs))
	for _, index := range next.Jobs {
		known[index.ID] = true
		attempts[index.AttemptDigest] = true
	}
	next.Jobs = append([]storeJobIndex(nil), next.Jobs...)
	for _, name := range names {
		id, valid := storeJobIDForName(name)
		if !valid || known[id] {
			continue
		}
		known[id] = true
		var selected *jobRecord
		var selectedSlot uint8
		for slot := range storeJobSlots {
			record, readErr := s.readRawJob(id, slot)
			if readErr == nil && (selected == nil || record.Receipt.GetSequence() > selected.Receipt.GetSequence()) {
				selected = record
				selectedSlot = slot
			}
		}
		if selected == nil || len(next.Jobs) >= storeMaxJobs {
			continue
		}
		index := storeIndexFor(selected, selectedSlot)
		if index.Sequence == 0 || attempts[index.AttemptDigest] {
			continue
		}
		index.Quarantined = true
		next.Jobs = append(next.Jobs, index)
		next.Sequence = max(next.Sequence, index.Sequence)
		attempts[index.AttemptDigest] = true
	}

	return nil
}

func (s *store) quarantineIndexedJob(
	index *storeJobIndex, prior *v1.PackageJobReceipt, proposal *v1.PackageUpgradeProposal,
) (*jobRecord, error) {
	record := s.quarantinedJob(index, prior, proposal)
	if index.Quarantined {
		return record, nil
	}

	if s.metadata.Sequence == ^uint64(0) {
		return nil, errors.New("package owner sequence is exhausted while quarantining lost evidence")
	}

	record.Receipt.Sequence = s.metadata.Sequence + 1
	journal, err := s.jobJournal(storeJournalUpdate, index, record, index.Slot^1)
	if err != nil {
		return nil, err
	}

	if err = s.beginTransaction(journal); err != nil {
		return nil, err
	}

	if err = s.recoverJobJournal(journal); err != nil {
		return nil, err
	}

	return record, nil
}
