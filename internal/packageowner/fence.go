package packageowner

import (
	"errors"
	"fmt"
	"os"
	"sync"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

const (
	prefixAnchorName     = ".systems-package-owner"
	prefixBindingName    = "binding.json"
	prefixBarrierName    = "barrier.json"
	prefixBarrierSpare   = "barrier.reserve"
	prefixPermanentLock  = "fence.lock"
	prefixTransaction    = "coordination.pending"
	prefixFixedFileCount = 4
)

type prefixBinding struct {
	Version   uint32                    `json:"version"`
	OwnerID   string                    `json:"owner_id"`
	Epoch     string                    `json:"epoch"`
	StorePath string                    `json:"store_path"`
	Prefix    string                    `json:"prefix"`
	Provider  string                    `json:"provider"`
	Native    homebrewexec.FileIdentity `json:"native"`
	Fence     storeObject               `json:"fence"`
	Anchor    storeObject               `json:"anchor"`
}

type prefixBarrier struct {
	Generation uint64 `json:"generation"`
	JobID      string `json:"job_id"`
	Active     bool   `json:"active"`
}

type prefixAnchor struct {
	prefix *os.File
	root   *os.File
	path   string
}

type prefixFence struct {
	mu         sync.Mutex
	descriptor *os.File
	value      uint64
}

func (f *prefixFence) file() *os.File {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.descriptor
}

func (f *prefixFence) generation() uint64 {
	return f.value
}

// Close never issues LOCK_UN: the worker inherits the same open file description.
func (f *prefixFence) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.descriptor == nil {
		return nil
	}

	err := f.descriptor.Close()
	f.descriptor = nil
	return err
}

func (anchor *prefixAnchor) Close() error {
	return errors.Join(anchor.root.Close(), anchor.prefix.Close())
}

func (s *store) enrollPrefix(identity *homebrewexec.Identity) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.withRegistry(func() error { return s.enrollPrefixLocked(identity) })
}

func (s *store) enrollPrefixLocked(identity *homebrewexec.Identity) error {
	enrolled := false
	for _, prefix := range s.metadata.Prefixes {
		if prefix.Prefix == identity.Prefix {
			enrolled = true
		}
	}

	if !enrolled && len(s.metadata.Prefixes) >= storeMaxPrefixes {
		return errors.New("package owner enrolled prefix capacity is exhausted")
	}

	anchor, err := openPrefixAnchor(s, identity, !enrolled)
	if err != nil {
		return err
	}

	if enrolled {
		err = s.validateEnrolledAnchor(anchor, identity)
	} else {
		err = s.registerPrefixAnchor(anchor, identity)
	}

	if err == nil {
		err = s.reconcilePrefixBarrier(anchor, identity)
	}

	return errors.Join(err, anchor.Close())
}

func (s *store) registerPrefixAnchor(anchor *prefixAnchor, identity *homebrewexec.Identity) error {
	object, err := storeDirectoryObject(anchor.root)
	if err != nil {
		return err
	}

	next := *s.metadata
	next.Prefixes = append(append([]storePrefixIndex(nil), s.metadata.Prefixes...), storePrefixIndex{
		Prefix: identity.Prefix, Provider: identity.ProviderID, Native: identity.PrefixObject, Anchor: object,
	})
	if _, err = storeEncodeMetadata(&next); err != nil {
		return err
	}

	prefix := next.Prefixes[len(next.Prefixes)-1]
	if err = s.beginTransaction(
		&storeJournal{Version: storeFormatVersion, Kind: storeJournalEnroll, Prefix: &prefix},
	); err != nil {
		return err
	}

	return s.commitMetadata(&next)
}

func (s *store) validateEnrolledAnchor(anchor *prefixAnchor, identity *homebrewexec.Identity) error {
	object, err := storeDirectoryObject(anchor.root)
	if err != nil {
		return err
	}

	for _, prefix := range s.metadata.Prefixes {
		if prefix.Prefix == identity.Prefix && prefix.Provider == identity.ProviderID &&
			prefix.Native == identity.PrefixObject && prefix.Anchor == object {
			return nil
		}
	}

	return errors.New("native prefix coordination anchor was not durably enrolled or was replaced")
}

func (s *store) claimPrefix(identity *homebrewexec.Identity, jobID string) (*prefixFence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkRoot(); err != nil {
		return nil, err
	}

	anchor, err := openPrefixAnchor(s, identity, false)
	if err != nil {
		return nil, err
	}

	lock, err := storeLockAt(anchor.root, prefixPermanentLock, 0)
	if err != nil {
		return nil, errors.Join(err, anchor.Close())
	}

	record, err := s.updateJobLocked(jobID, func(record *jobRecord) error {
		return s.claimPrefixLocked(anchor, identity, record)
	})
	err = errors.Join(err, anchor.Close())
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}

	return &prefixFence{descriptor: lock, value: record.FenceGeneration}, nil
}

func (s *store) claimPrefixLocked(anchor *prefixAnchor, identity *homebrewexec.Identity, record *jobRecord) error {
	if record.StorageQuarantined || record.Config.Prefix != identity.Prefix ||
		record.Selection.Identity.ProviderID != identity.ProviderID ||
		record.Selection.Identity.PrefixObject != identity.PrefixObject || record.FenceGeneration != 0 {
		return errors.New("package job does not match this unclaimed native prefix")
	}

	if err := s.validateEnrolledAnchor(anchor, identity); err != nil {
		return err
	}

	workers, err := s.countCharges(true)
	if err != nil {
		return err
	}

	if record.Receipt.GetActiveBarrier() {
		workers--
	}

	if workers >= storeMaxWorkers {
		return errors.New("package owner native worker capacity is exhausted")
	}

	barrier, err := s.readPrefixBarrier(anchor)
	if err != nil {
		return err
	}

	if barrier.Active {
		return errors.New("native prefix has an unresolved durable operation barrier")
	}

	if barrier.Generation == ^uint64(0) {
		return errors.New("native prefix fence generation is exhausted")
	}

	barrier.Generation++
	barrier.JobID = record.Receipt.GetRef().GetJobId()
	barrier.Active = true
	if err = s.writePrefixBarrier(anchor, barrier); err != nil {
		return err
	}

	record.FenceGeneration = barrier.Generation
	record.Receipt.ActiveBarrier = true
	return nil
}

func (s *store) readPrefixBarrier(anchor *prefixAnchor) (*prefixBarrier, error) {
	if err := storeRequireAbsent(anchor.root, prefixTransaction); err != nil {
		return nil, fmt.Errorf("native prefix coordination durability is unresolved: %w", err)
	}

	content, err := storeReadAt(anchor.root, prefixBarrierName)
	if err != nil {
		return nil, err
	}

	var barrier prefixBarrier
	if err = s.unseal("prefix/"+anchor.path+"/barrier", content, &barrier); err != nil {
		return nil, err
	}

	if (barrier.Generation == 0 && (barrier.Active || barrier.JobID != "")) ||
		(barrier.Generation != 0 && !storeValidID(barrier.JobID)) {
		return nil, errors.New("native prefix durable barrier is invalid")
	}

	return &barrier, nil
}

func (s *store) writePrefixBarrier(anchor *prefixAnchor, barrier *prefixBarrier) error {
	content, err := s.seal("prefix/"+anchor.path+"/barrier", barrier)
	if err != nil {
		return err
	}

	if err = storeCreateAt(
		anchor.root,
		prefixTransaction,
		[]byte("package-owner prefix transaction v1\n"),
		false,
	); err != nil {
		return s.storageFailure(err)
	}

	if err = storeSyncDirectory(anchor.root); err != nil {
		return s.storageFailure(err)
	}

	if err = storeReplaceReservedAt(anchor.root, prefixBarrierName, prefixBarrierSpare, content); err != nil {
		return s.storageFailure(err)
	}

	if err = storeRemoveAt(anchor.root, prefixTransaction); err != nil {
		return s.storageFailure(err)
	}

	return s.storageFailure(storeSyncDirectory(anchor.root))
}

func (s *store) clearPrefix(record *jobRecord) error {
	if record == nil || record.Receipt == nil || record.FenceGeneration == 0 {
		return errors.New("native prefix release lacks a durable fenced job")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	_, err := s.updateJobLocked(record.Receipt.GetRef().GetJobId(), func(current *jobRecord) error {
		if current.Receipt.GetSequence() != record.Receipt.GetSequence() ||
			current.FenceGeneration != record.FenceGeneration || !storeSettled(current) {
			return errors.New("native prefix release lacks current durable native wait and drainage proof")
		}

		return s.clearPrefixLocked(current)
	})
	return err
}

func (s *store) clearPrefixLocked(record *jobRecord) error {
	anchor, err := openPrefixAnchor(s, &record.Selection.Identity, false)
	if err != nil {
		return err
	}

	if err = s.validateEnrolledAnchor(anchor, &record.Selection.Identity); err != nil {
		return errors.Join(err, anchor.Close())
	}

	barrier, err := s.readPrefixBarrier(anchor)
	if err == nil &&
		(barrier.Generation != record.FenceGeneration || barrier.JobID != record.Receipt.GetRef().GetJobId()) {
		err = errors.New("native prefix release does not match the durable active generation")
	}

	if err == nil && barrier.Active {
		barrier.Active = false
		err = s.writePrefixBarrier(anchor, barrier)
	}

	err = errors.Join(err, anchor.Close())
	if err == nil {
		record.Receipt.ActiveBarrier = false
	}

	return err
}

func adoptPrefixFence(record *jobRecord, fd uintptr) (*prefixFence, error) {
	file, err := storeAdoptDescriptor(fd)
	if err != nil {
		return nil, err
	}

	if record == nil || record.ownerStore == nil || record.Receipt == nil || record.FenceGeneration == 0 {
		return nil, errors.Join(errors.New("inherited prefix fence lacks a store-bound job"), file.Close())
	}

	s := record.ownerStore
	s.mu.Lock()
	defer s.mu.Unlock()

	err = s.withRegistry(func() error { return s.validateInheritedFence(record, file) })
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}

	return &prefixFence{descriptor: file, value: record.FenceGeneration}, nil
}

func (s *store) validateInheritedFence(record *jobRecord, file *os.File) error {
	current, err := s.readJobLocked(record.Receipt.GetRef().GetJobId())
	if err != nil {
		return err
	}

	if current.WorkerNonce != record.WorkerNonce || current.FenceGeneration != record.FenceGeneration ||
		!current.Receipt.GetActiveBarrier() {
		return errors.New("inherited prefix fence does not match the current private job binding")
	}

	anchor, err := openPrefixAnchor(s, &current.Selection.Identity, false)
	if err != nil {
		return err
	}

	err = s.validateInheritedAnchor(anchor, current, file)
	return errors.Join(err, anchor.Close())
}

func (s *store) validateInheritedAnchor(anchor *prefixAnchor, record *jobRecord, file *os.File) error {
	if err := s.validateEnrolledAnchor(anchor, &record.Selection.Identity); err != nil {
		return err
	}

	barrier, err := s.readPrefixBarrier(anchor)
	if err != nil {
		return err
	}

	if !barrier.Active || barrier.Generation != record.FenceGeneration ||
		barrier.JobID != record.Receipt.GetRef().GetJobId() {
		return errors.New("inherited prefix fence does not match the durable active barrier")
	}

	return storeCheckInheritedDescriptor(anchor.root, prefixPermanentLock, file)
}

func (s *store) reconcilePrefixBarrier(anchor *prefixAnchor, identity *homebrewexec.Identity) error {
	barrier, err := s.readPrefixBarrier(anchor)
	if err != nil || !barrier.Active {
		return err
	}

	record, err := s.readJobLocked(barrier.JobID)
	if err != nil {
		return err
	}

	if record.FenceGeneration == barrier.Generation && record.Receipt.GetActiveBarrier() {
		return nil
	}

	if record.FenceGeneration != 0 || (!record.StorageQuarantined && record.Config.Prefix != identity.Prefix) {
		return errors.New("durable native prefix barrier conflicts with its admitted job")
	}

	lock, err := storeLockAt(s.root, storeJobLockname(barrier.JobID), 0)
	if err != nil {
		return err
	}

	_, err = s.mutateJob(barrier.JobID, func(current *jobRecord) error {
		current.FenceGeneration = barrier.Generation
		current.Receipt.ActiveBarrier = true
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE
		if current.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED {
			current.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED
		}
		if !current.Receipt.GetNativeResult().GetStarted() {
			current.Receipt.NativeResult = &v1.PackageNativeResult{
				Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE,
			}
		}
		current.Receipt.RecoveryReason = "Recovered the durable native prefix barrier; no native work was replayed."
		return nil
	})
	return errors.Join(err, lock.Close())
}
