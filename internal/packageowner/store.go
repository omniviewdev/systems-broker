package packageowner

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	storeMetadataReserve = "owner.reserve"
	storeLockWait        = 2 * time.Second
	storeMaxAdmitted     = 4
	storeMaxWorkers      = 2
)

type store struct {
	mu        sync.Mutex
	directory string
	root      *os.File
	object    storeObject
	metadata  *storeMetadata
	secret    [32]byte
}

func openStore(directory string, create bool) (*store, error) {
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || directory == string(filepath.Separator) {
		return nil, errors.New("package owner state directory must be a canonical absolute private path")
	}

	root, object, created, err := storeOpenRoot(directory, create)
	if err != nil {
		return nil, err
	}

	s := &store{directory: directory, root: root, object: object}
	if created {
		err = s.initialize()
	} else {
		err = s.withRegistry(func() error { return s.validateLayout() })
	}

	if err != nil {
		return nil, errors.Join(err, root.Close())
	}

	return s, nil
}

func (s *store) initialize() error {
	owner, err := storeRandomID()
	if err != nil {
		return err
	}

	epoch, err := storeRandomID()
	if err != nil {
		return err
	}

	if _, err = rand.Read(s.secret[:]); err != nil {
		return fmt.Errorf("generate package owner authentication secret: %w", err)
	}

	s.metadata = &storeMetadata{
		Version: storeFormatVersion, OwnerID: owner, Epoch: epoch,
		Secret: hex.EncodeToString(s.secret[:]), Path: s.directory, Root: s.object,
		Jobs: []storeJobIndex{}, Prefixes: []storePrefixIndex{},
	}

	return s.initializeFiles()
}

func (s *store) initializeFiles() error {
	for _, name := range []string{storeRegistryLock, storeListenerLock} {
		if err := storeCreateAt(s.root, name, nil, false); err != nil {
			return err
		}
	}

	registry, err := storeFileObjectAt(s.root, storeRegistryLock)
	if err != nil {
		return err
	}

	listener, err := storeFileObjectAt(s.root, storeListenerLock)
	if err != nil {
		return err
	}

	s.metadata.RegistryLock = registry
	s.metadata.ListenerLock = listener
	content, err := storeEncodeMetadata(s.metadata)
	if err != nil {
		return err
	}

	if err = storeCreateAt(s.root, storeMetadataName, content, true); err != nil {
		return err
	}

	if err = storeCreateAt(s.root, storeMetadataReserve, nil, true); err != nil {
		return err
	}

	if err = storeCreateAt(s.root, storeJournalReserve, nil, true); err != nil {
		return err
	}

	return storeSyncDirectory(s.root)
}

func storeRandomID() (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("generate package owner identity: %w", err)
	}

	return hex.EncodeToString(random[:]), nil
}

func (s *store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.root == nil {
		return nil
	}

	err := s.root.Close()
	s.root = nil
	return err
}

func (s *store) ownerIdentity() *v1.PackageOwnerIdentity {
	s.mu.Lock()
	defer s.mu.Unlock()

	return &v1.PackageOwnerIdentity{
		OwnerId: s.metadata.OwnerID, StoreEpoch: s.metadata.Epoch,
		Authentication: v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID,
	}
}

func (s *store) rootPath() string {
	return s.directory
}

func (s *store) lockListener() (io.Closer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var listener *os.File
	err := s.withRegistry(func() error {
		var lockErr error
		listener, lockErr = storeLockAt(s.root, storeListenerLock, 0)
		return lockErr
	})
	if err != nil {
		if listener != nil {
			err = errors.Join(err, listener.Close())
		}

		return nil, err
	}

	return listener, err
}

func (s *store) checkRoot() error {
	if s.root == nil {
		return os.ErrClosed
	}

	return storeCheckRoot(s.root, s.directory, s.object)
}

// withRegistry holds the central cross-process sequence/index lock. Caller holds s.mu.
func (s *store) withRegistry(operation func() error) error {
	if err := s.checkRoot(); err != nil {
		return err
	}

	lock, err := storeLockAt(s.root, storeRegistryLock, storeLockWait)
	if err != nil {
		return err
	}

	err = s.loadRegistry()
	if err == nil {
		err = operation()
	}

	return errors.Join(err, lock.Close())
}

func (s *store) loadRegistry() error {
	content, err := storeReadAt(s.root, storeMetadataName)
	if err != nil {
		return err
	}

	metadata, err := storeDecodeMetadata(content)
	if err != nil {
		return err
	}

	if err = s.validateMetadata(metadata); err != nil {
		return err
	}

	secret, err := hex.DecodeString(metadata.Secret)
	if err != nil || len(secret) != len(s.secret) {
		return errors.New("package owner store authentication secret is invalid")
	}

	copy(s.secret[:], secret)
	s.metadata = metadata
	return s.recoverJournal()
}

func (s *store) validateMetadata(metadata *storeMetadata) error {
	if err := s.validateMetadataIdentity(metadata); err != nil {
		return err
	}

	if err := s.validatePermanentLocks(metadata); err != nil {
		return err
	}

	if err := s.validatePrefixRegistry(metadata.Prefixes); err != nil {
		return err
	}

	return storeValidateJobRegistry(metadata.Jobs, metadata.Sequence)
}

func (s *store) validateMetadataIdentity(metadata *storeMetadata) error {
	if metadata.Version != storeFormatVersion || metadata.Path != s.directory || metadata.Root != s.object ||
		!storeValidID(metadata.OwnerID) || !storeValidID(metadata.Epoch) || !storeValidDigest(metadata.Secret) ||
		len(metadata.Jobs) > storeMaxJobs || len(metadata.Prefixes) > storeMaxPrefixes || metadata.ExpiryFloor < 0 {
		return errors.New("package owner store identity, format, or registry is invalid")
	}

	if s.metadata != nil && (metadata.OwnerID != s.metadata.OwnerID || metadata.Epoch != s.metadata.Epoch ||
		metadata.Secret != s.metadata.Secret || metadata.Sequence < s.metadata.Sequence ||
		metadata.RegistryLock != s.metadata.RegistryLock || metadata.ListenerLock != s.metadata.ListenerLock ||
		metadata.ExpiryFloor < s.metadata.ExpiryFloor || (s.metadata.AdmissionBlocked && !metadata.AdmissionBlocked)) {
		return errors.New("package owner store epoch, secret, or sequence changed")
	}

	return nil
}

func (s *store) validatePrefixRegistry(registry []storePrefixIndex) error {
	prefixes := make(map[string]bool, len(registry))
	for position := range registry {
		prefix := &registry[position]
		if !filepath.IsAbs(prefix.Prefix) || filepath.Clean(prefix.Prefix) != prefix.Prefix ||
			len(prefix.Prefix) > 4096 || prefix.Provider == "" || len(prefix.Provider) > 256 ||
			!prefix.Native.Known || prefix.Native.UID != s.object.UID || prefix.Anchor.UID != s.object.UID ||
			prefixes[prefix.Prefix] {
			return errors.New("package owner enrolled prefix registry is invalid")
		}

		prefixes[prefix.Prefix] = true
	}

	return nil
}

func storeValidateJobRegistry(registry []storeJobIndex, sequence uint64) error {
	ids := make(map[string]bool, len(registry))
	attempts := make(map[string]bool, len(registry))
	for position := range registry {
		index := &registry[position]
		if !storeValidID(index.ID) || !storeValidDigest(index.AttemptDigest) || index.Slot >= storeJobSlots ||
			index.Sequence == 0 || index.Sequence > sequence || index.IntentDigest == "" ||
			len(index.IntentDigest) > 256 || index.Actor == "" || len(index.Actor) > 256 ||
			index.Provider == "" || len(index.Provider) > 256 || index.Expires <= 0 ||
			ids[index.ID] || attempts[index.AttemptDigest] {
			return errors.New("package owner job registry contains an invalid or duplicate binding")
		}

		ids[index.ID] = true
		attempts[index.AttemptDigest] = true
	}

	return nil
}

func (s *store) validateLayout() error {
	names, err := storeNamesAt(s.root, storeMaxFiles)
	if err != nil {
		return err
	}

	expected, err := s.layoutRequirements()
	if err != nil {
		return err
	}

	present := make(map[string]bool, len(names))
	for _, name := range names {
		present[name] = true
		if err = s.validateLayoutEntry(name, expected); err != nil {
			return err
		}
	}

	for name, required := range expected {
		if required && !present[name] {
			return errors.New("package owner store is missing a required private file")
		}
	}

	return nil
}

func (s *store) layoutRequirements() (map[string]bool, error) {
	expected := map[string]bool{
		storeMetadataName: true, storeMetadataReserve: true,
		storeRegistryLock: true, storeListenerLock: true,
		storeJournalReserve: true,
	}
	for position := range s.metadata.Jobs {
		index := &s.metadata.Jobs[position]
		record, err := s.readIndexedJob(index)
		if err != nil {
			return nil, err
		}

		required := !record.StorageQuarantined
		expected[storeJobFilename(index.ID, 0)] = required
		expected[storeJobFilename(index.ID, 1)] = required
		expected[storeJobLockname(index.ID)] = required
	}

	return expected, nil
}

func (s *store) validateLayoutEntry(name string, expected map[string]bool) error {
	if name == "native" {
		return storeValidateNativeAt(s.root)
	}

	required, known := expected[name]
	if !known && s.metadata.AdmissionBlocked {
		_, known = storeJobIDForName(name)
	}

	if !known {
		return errors.New("package owner store contains an unexpected private file")
	}

	if !required {
		return nil
	}

	return storeValidateAt(s.root, name, name == storeMetadataReserve || storeIsJobSlot(name))
}

func storeIsJobSlot(name string) bool {
	return len(name) > 6 && name[:4] == "job-" && (name[len(name)-2:] == ".a" || name[len(name)-2:] == ".b")
}

func (s *store) beginTransaction(journal *storeJournal) error {
	content, err := s.seal("journal", journal)
	if err != nil {
		return err
	}

	pending, err := storeExistsAt(s.root, storeTransaction)
	if err != nil {
		return err
	}

	if pending {
		return errors.New("a typed package owner storage journal is already active")
	}

	if err = storeWriteReservedAt(s.root, storeJournalReserve, content); err != nil {
		return s.storageFailure(err)
	}

	if err = storeMoveAt(s.root, storeJournalReserve, storeTransaction); err != nil {
		return s.storageFailure(err)
	}

	return s.storageFailure(storeSyncDirectory(s.root))
}

func (s *store) commitMetadata(next *storeMetadata) error {
	if err := s.writeMetadata(next); err != nil {
		return err
	}

	return s.finishTransaction(next)
}

func (s *store) writeMetadata(next *storeMetadata) error {
	content, err := storeEncodeMetadata(next)
	if err != nil {
		return s.storageFailure(err)
	}

	return s.storageFailure(storeReplaceReservedAt(s.root, storeMetadataName, storeMetadataReserve, content))
}

func (s *store) finishTransaction(next *storeMetadata) error {
	if err := storeMoveAt(s.root, storeTransaction, storeJournalReserve); err != nil {
		return s.storageFailure(err)
	}

	if err := storeSyncDirectory(s.root); err != nil {
		return s.storageFailure(err)
	}

	s.metadata = next
	return nil
}

func (s *store) storageFailure(err error) error {
	if err == nil {
		return nil
	}

	return &storeDurabilityError{cause: err}
}

func (s *store) createJob(record *jobRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.withRegistry(func() error { return s.createJobLocked(record) })
}

func (s *store) createJobLocked(record *jobRecord) error {
	if s.metadata.AdmissionBlocked {
		return errors.New("new package admissions are fenced after an unauthenticated storage journal failure")
	}

	if err := s.validateJob(record); err != nil {
		return err
	}

	id := record.Receipt.GetRef().GetJobId()
	for _, index := range s.metadata.Jobs {
		if index.ID == id || index.AttemptDigest == record.Receipt.GetAttemptTokenDigest() {
			return fmt.Errorf("package job or attempt already exists: %w", os.ErrExist)
		}
	}

	active, err := s.countCharges(false)
	if err != nil {
		return err
	}

	if active >= storeMaxAdmitted {
		return errors.New("package owner admitted attempt capacity is exhausted")
	}

	if err = s.verifyAttemptLocked(
		record.Proposal.GetAttemptToken(),
		record.Receipt.GetIntentDigest(),
		record.Receipt.GetAuthenticatedActor(),
		record.Receipt.GetIdentity().GetProviderInstanceId(),
		time.Now(),
	); err != nil {
		return err
	}

	claims, err := s.parseAttempt(record.Proposal.GetAttemptToken())
	if err != nil || claims.Expires != record.Receipt.GetAttemptTokenExpiresUnixNano() {
		return errors.New("package job token promise differs from its authenticated expiration")
	}

	if len(s.metadata.Jobs) >= storeMaxJobs {
		pruned, pruneErr := s.pruneExpiredJobLocked(time.Now())
		if pruneErr != nil {
			return pruneErr
		}

		if !pruned {
			return errors.New("package owner retained job capacity is exhausted")
		}
	}

	return s.reserveJob(record)
}

func (s *store) reserveJob(record *jobRecord) error {
	if s.metadata.Sequence == ^uint64(0) {
		return errors.New("package owner sequence is exhausted")
	}

	record.Receipt.Sequence = s.metadata.Sequence + 1
	content, err := s.encodeJob(record)
	if err != nil {
		return err
	}

	// Reserve space for later native identity, target verification, and bounded receipt reasons.
	if len(content) > storeRecordBytes-16*1024 {
		return errors.New("package job leaves insufficient reserved receipt capacity")
	}

	next := *s.metadata
	next.Sequence = record.Receipt.GetSequence()
	next.Jobs = append(append([]storeJobIndex(nil), s.metadata.Jobs...), storeIndexFor(record, 0))
	if _, err = storeEncodeMetadata(&next); err != nil {
		return err
	}

	journal, err := s.jobJournal(storeJournalCreate, nil, record, 0)
	if err != nil {
		return err
	}

	if err = s.beginTransaction(journal); err != nil {
		return err
	}

	id := record.Receipt.GetRef().GetJobId()
	for slot := range storeJobSlots {
		if err = storeCreateAt(s.root, storeJobFilename(id, slot), content, true); err != nil {
			return s.storageFailure(err)
		}
	}

	if err = storeCreateAt(s.root, storeJobLockname(id), nil, false); err != nil {
		return s.storageFailure(err)
	}

	if err = s.commitMetadata(&next); err != nil {
		return err
	}

	record.ownerStore = s
	return nil
}

func (s *store) readJob(id string) (*jobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !storeValidID(id) {
		return nil, errors.New("package job ID is invalid")
	}

	var record *jobRecord
	err := s.withRegistry(func() error {
		var readErr error
		record, readErr = s.readJobLocked(id)
		return readErr
	})
	return record, err
}

func (s *store) readJobLocked(id string) (*jobRecord, error) {
	for position := range s.metadata.Jobs {
		index := &s.metadata.Jobs[position]
		if index.ID == id {
			return s.readIndexedJob(index)
		}
	}

	return nil, fmt.Errorf("package job is not retained: %w", os.ErrNotExist)
}

func (s *store) readIndexedJob(index *storeJobIndex) (*jobRecord, error) {
	record, err := s.readRawJob(index.ID, index.Slot)
	if err != nil || !storeIndexMatches(index, record) {
		if err == nil && storeRecordBinding(index, record) {
			return s.quarantineIndexedJob(index, record.Receipt, record.Proposal)
		}

		other, otherErr := s.readRawJob(index.ID, index.Slot^1)
		if otherErr == nil && storeRecordBinding(index, other) {
			return s.quarantineIndexedJob(index, other.Receipt, other.Proposal)
		}

		return s.quarantineIndexedJob(index, nil, nil)
	}

	if err = storeValidateAt(s.root, storeJobLockname(index.ID), false); err != nil {
		return s.quarantineIndexedJob(index, record.Receipt, record.Proposal)
	}

	return record, nil
}

func (s *store) listJobs() ([]*jobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var records []*jobRecord
	err := s.withRegistry(func() error {
		records = make([]*jobRecord, 0, len(s.metadata.Jobs))
		for position := range s.metadata.Jobs {
			record, readErr := s.readIndexedJob(&s.metadata.Jobs[position])
			if readErr != nil {
				return readErr
			}

			records = append(records, record)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(records, func(left, right int) bool {
		return records[left].Receipt.GetSequence() > records[right].Receipt.GetSequence()
	})
	return records, nil
}

func (s *store) findAttempt(tokenDigest string) (*jobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !storeValidDigest(tokenDigest) {
		return nil, errors.New("package attempt digest is invalid")
	}

	var record *jobRecord
	err := s.withRegistry(func() error {
		for position := range s.metadata.Jobs {
			index := &s.metadata.Jobs[position]
			if index.AttemptDigest == tokenDigest {
				var readErr error
				record, readErr = s.readIndexedJob(index)
				return readErr
			}
		}

		return fmt.Errorf("package attempt is not retained: %w", os.ErrNotExist)
	})
	return record, err
}

// storeJobUnchangedError skips persistence when a locked observation is already newer
// or no transition is needed. Callbacks must return it before mutating the record.
type storeJobUnchangedError struct{}

func (storeJobUnchangedError) Error() string {
	return "package job transition is unchanged"
}

func (s *store) updateJob(id string, mutate func(*jobRecord) error) (*jobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.updateJobLocked(id, mutate)
}

func (s *store) updateJobLocked(id string, mutate func(*jobRecord) error) (*jobRecord, error) {
	if !storeValidID(id) || mutate == nil {
		return nil, errors.New("package job update is invalid")
	}

	if err := s.checkRoot(); err != nil {
		return nil, err
	}

	lock, err := storeLockAt(s.root, storeJobLockname(id), storeLockWait)
	if err != nil {
		return nil, err
	}

	var updated *jobRecord
	err = s.withRegistry(func() error {
		var updateErr error
		updated, updateErr = s.mutateJob(id, mutate)
		return updateErr
	})
	return updated, errors.Join(err, lock.Close())
}

func (s *store) mutateJob(id string, mutate func(*jobRecord) error) (*jobRecord, error) {
	record, err := s.readJobLocked(id)
	if err != nil {
		return nil, err
	}

	before := *record
	before.Receipt = proto.CloneOf(record.Receipt)
	before.Proposal = proto.CloneOf(record.Proposal)
	before.Selection.InstalledVersions = append([]string(nil), record.Selection.InstalledVersions...)
	if err = mutate(record); err != nil {
		if _, unchanged := errors.AsType[storeJobUnchangedError](err); unchanged {
			return record, nil
		}
		return nil, err
	}

	if err = s.validateJob(record); err != nil {
		return nil, err
	}

	if err = storeValidateMutation(&before, record); err != nil {
		return nil, err
	}

	if s.metadata.Sequence == ^uint64(0) {
		return nil, errors.New("package owner sequence is exhausted")
	}

	record.Receipt.Sequence = s.metadata.Sequence + 1
	return s.persistMutation(id, record)
}

func storeValidateMutation(before, after *jobRecord) error {
	left := storeIndexFor(before, 0)
	right := storeIndexFor(after, 0)
	left.Sequence = 0
	right.Sequence = 0
	left.ActiveBarrier = false
	right.ActiveBarrier = false
	left.FenceGeneration = 0
	right.FenceGeneration = 0
	if left != right || before.Receipt.GetCreatedUnixNano() != after.Receipt.GetCreatedUnixNano() ||
		!proto.Equal(before.Receipt.GetIdentity(), after.Receipt.GetIdentity()) ||
		!proto.Equal(before.Receipt.GetSelection(), after.Receipt.GetSelection()) ||
		!proto.Equal(before.Proposal, after.Proposal) || !reflect.DeepEqual(before.Selection, after.Selection) ||
		before.Config != after.Config || before.WorkerNonce != after.WorkerNonce ||
		before.WorkerSocket != after.WorkerSocket ||
		(before.FenceGeneration != 0 && before.FenceGeneration != after.FenceGeneration) {
		return errors.New("package job update changed an immutable admitted binding")
	}

	if (before.NativeWaitComplete && !after.NativeWaitComplete) ||
		(before.NativeDrainComplete && !after.NativeDrainComplete) ||
		(before.Receipt.GetOutput().GetComplete() && !after.Receipt.GetOutput().GetComplete()) ||
		(before.Receipt.GetNativeResult().GetStarted() && !after.Receipt.GetNativeResult().GetStarted()) ||
		(before.Receipt.GetNativeResult().GetExited() && !after.Receipt.GetNativeResult().GetExited()) ||
		(before.Receipt.GetSubmission() == v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED &&
			after.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED) ||
		(before.NativeWaitComplete && !proto.Equal(before.Receipt.GetNativeResult(), after.Receipt.GetNativeResult())) {
		return errors.New("package job update erased positive native submission, wait, or drainage evidence")
	}

	return nil
}

func (s *store) persistMutation(id string, record *jobRecord) (*jobRecord, error) {
	content, err := s.encodeJob(record)
	if err != nil {
		return nil, err
	}

	next := *s.metadata
	next.Jobs = append([]storeJobIndex(nil), s.metadata.Jobs...)
	position := -1
	for index := range next.Jobs {
		if next.Jobs[index].ID == id {
			position = index
			break
		}
	}

	if position < 0 {
		return nil, os.ErrNotExist
	}

	slot := next.Jobs[position].Slot ^ 1
	next.Sequence = record.Receipt.GetSequence()
	next.Jobs[position] = storeIndexFor(record, slot)
	if _, err = storeEncodeMetadata(&next); err != nil {
		return nil, err
	}

	prior := s.metadata.Jobs[position]
	journal, err := s.jobJournal(storeJournalUpdate, &prior, record, slot)
	if err != nil {
		return nil, err
	}

	if err = s.beginTransaction(journal); err != nil {
		return nil, err
	}

	if err = storeWriteReservedAt(s.root, storeJobFilename(id, slot), content); err != nil {
		return nil, s.storageFailure(err)
	}

	if err = s.commitMetadata(&next); err != nil {
		return nil, err
	}

	return record, nil
}

func (s *store) countCharges(workers bool) (int, error) {
	count := 0
	for position := range s.metadata.Jobs {
		record, err := s.readIndexedJob(&s.metadata.Jobs[position])
		if err != nil {
			return 0, err
		}

		if record.Receipt.GetActiveBarrier() || (!workers && !storeSettled(record)) {
			count++
		}
	}

	return count, nil
}

func (s *store) validatePermanentLocks(metadata *storeMetadata) error {
	registry, err := storeFileObjectAt(s.root, storeRegistryLock)
	if err != nil {
		return err
	}

	listener, err := storeFileObjectAt(s.root, storeListenerLock)
	if err != nil {
		return err
	}

	if registry != metadata.RegistryLock || listener != metadata.ListenerLock {
		return errors.New("package owner permanent listener or registry lock was replaced")
	}

	return nil
}

type storeLockBusyError struct {
	cause error
}

func (failure *storeLockBusyError) Error() string {
	return "package owner permanent file is locked: " + failure.cause.Error()
}

func (failure *storeLockBusyError) Unwrap() error {
	return failure.cause
}

// Only expired, known-settled, unfenced jobs may leave the bounded registry.
func (s *store) pruneExpiredJobLocked(now time.Time) (bool, error) {
	for position := range s.metadata.Jobs {
		index := &s.metadata.Jobs[position]
		if index.Expires > max(now.UnixNano(), s.metadata.ExpiryFloor) {
			continue
		}

		record, err := s.readIndexedJob(index)
		if err != nil {
			return false, err
		}

		if record.Receipt.GetActiveBarrier() || !storeSettled(record) {
			continue
		}

		lock, err := storeLockAt(s.root, storeJobLockname(index.ID), 0)
		if err != nil {
			if _, busy := errors.AsType[*storeLockBusyError](err); busy {
				continue
			}

			return false, err
		}

		err = s.retireJobLocked(position, index, now)
		return err == nil, errors.Join(err, lock.Close())
	}

	return false, nil
}

func (s *store) retireJobLocked(position int, index *storeJobIndex, now time.Time) error {
	next := *s.metadata
	next.Jobs = make([]storeJobIndex, len(s.metadata.Jobs)-1)
	copy(next.Jobs, s.metadata.Jobs[:position])
	copy(next.Jobs[position:], s.metadata.Jobs[position+1:])
	journal := &storeJournal{
		Version: storeFormatVersion, Kind: storeJournalRetire, Before: index,
		ExpiryFloor: max(now.UnixNano(), s.metadata.ExpiryFloor),
	}
	next.ExpiryFloor = journal.ExpiryFloor
	if err := s.beginTransaction(journal); err != nil {
		return err
	}

	if err := s.writeMetadata(&next); err != nil {
		return err
	}

	for _, name := range []string{storeJobFilename(index.ID, 0), storeJobFilename(index.ID, 1), storeJobLockname(index.ID)} {
		if err := storeRemoveAt(s.root, name); err != nil {
			return s.storageFailure(err)
		}
	}

	return s.finishTransaction(&next)
}
