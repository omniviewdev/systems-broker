//go:build darwin || linux

package packageowner

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func storeTestIndex(t *testing.T, s *store, id string) *storeJobIndex {
	t.Helper()
	for position := range s.metadata.Jobs {
		if s.metadata.Jobs[position].ID == id {
			return &s.metadata.Jobs[position]
		}
	}
	t.Fatal("test job is not indexed")
	return nil
}

func reopenInterruptedStore(t *testing.T, s *store) *store {
	t.Helper()
	path := s.rootPath()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(path, false)
	if err != nil {
		t.Fatalf("interrupted typed journal disabled store: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := reopened.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	return reopened
}

func TestCreateJournalRecoversEveryDurableReservationEdge(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"journal", "partial-core", "first-core", "both-cores", "indexed", "renamed-no-reserve"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			s := newStoreTest(t)
			identity := storeTestIdentity(t, s, "prefix")
			if err := s.createJob(storeTestRecord(t, s, &identity, "unrelated")); err != nil {
				t.Fatal(err)
			}
			record := storeTestRecord(t, s, &identity, "interrupted")
			runStoreRegistryTest(t, s, func() error {
				return writeCreateJournalTest(s, record, point)
			})
			reopened := reopenInterruptedStore(t, s)
			checkCreateJournalRecovery(t, reopened, record, point)
		})
	}
}

func runStoreRegistryTest(t *testing.T, s *store, operation func() error) {
	t.Helper()
	s.mu.Lock()
	err := s.withRegistry(operation)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
}

func writeCreateJournalTest(s *store, record *jobRecord, point string) error {
	record.Receipt.Sequence = s.metadata.Sequence + 1
	journal, err := s.jobJournal(storeJournalCreate, nil, record, 0)
	if err != nil {
		return err
	}
	if err = s.beginTransaction(journal); err != nil {
		return err
	}
	content, err := s.encodeJob(record)
	if err != nil {
		return err
	}
	if point == "journal" {
		return nil
	}
	if point == "partial-core" {
		if err = storeCreateAt(s.root, storeJobFilename("interrupted", 0), content[:23], false); err != nil {
			return err
		}
		return storeSyncDirectory(s.root)
	}
	if err = storeCreateAt(s.root, storeJobFilename("interrupted", 0), content, true); err != nil {
		return err
	}
	if point == "first-core" {
		return storeSyncDirectory(s.root)
	}
	if err = storeCreateAt(s.root, storeJobFilename("interrupted", 1), content, true); err != nil {
		return err
	}
	if err = storeCreateAt(s.root, storeJobLockname("interrupted"), nil, false); err != nil {
		return err
	}
	if point == "both-cores" {
		return storeSyncDirectory(s.root)
	}
	next := *s.metadata
	next.Jobs = append(append([]storeJobIndex(nil), next.Jobs...), *journal.After)
	next.Sequence = record.Receipt.GetSequence()
	if point == "indexed" {
		return s.writeMetadata(&next)
	}
	return writeRenamedTestMetadata(s, &next)
}

func writeRenamedTestMetadata(s *store, next *storeMetadata) error {
	metadata, err := storeEncodeMetadata(next)
	if err != nil {
		return err
	}
	if err = storeWriteReservedAt(s.root, storeMetadataReserve, metadata); err != nil {
		return err
	}
	if err = storeMoveAt(s.root, storeMetadataReserve, storeMetadataName); err != nil {
		return err
	}
	return storeSyncDirectory(s.root)
}

func checkCreateJournalRecovery(t *testing.T, reopened *store, record *jobRecord, point string) {
	t.Helper()
	retained, err := reopened.findAttempt(record.Receipt.GetAttemptTokenDigest())
	if err != nil {
		t.Fatalf("durable attempt reservation disappeared: %v", err)
	}
	if retained.Receipt.GetRef().GetJobId() != "interrupted" {
		t.Fatal("reservation moved to another job")
	}
	wantQuarantine := point == "journal" || point == "partial-core"
	if retained.StorageQuarantined != wantQuarantine {
		t.Fatalf("quarantine = %v, want %v", retained.StorageQuarantined, wantQuarantine)
	}
	if wantQuarantine &&
		retained.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED {
		t.Fatal("missing private core became a false no-submission claim")
	}
	if retained.Proposal == nil || retained.Proposal.GetProposalId() != record.Proposal.GetProposalId() ||
		retained.Receipt.GetIdentity().GetCodeDigest() != record.Receipt.GetIdentity().GetCodeDigest() ||
		retained.Receipt.GetSelection().GetCanonicalName() != record.Receipt.GetSelection().GetCanonicalName() {
		t.Fatal("typed journal lost exact read-only proposal or execution evidence")
	}
	checkCreateJournalBinding(t, reopened, record)
}

func checkCreateJournalBinding(t *testing.T, reopened *store, record *jobRecord) {
	t.Helper()
	if err := reopened.createJob(record); !errors.Is(err, os.ErrExist) {
		t.Fatalf("interrupted token could be admitted twice: %v", err)
	}
	if _, err := reopened.updateJob("unrelated", func(current *jobRecord) error {
		current.Receipt.Output.StdoutBytes++
		return nil
	}); err != nil {
		t.Fatalf("unrelated valid job could not settle: %v", err)
	}
	if err := reopened.verifyAttempt(
		record.Proposal.GetAttemptToken(),
		record.Receipt.GetIntentDigest(),
		record.Receipt.GetAuthenticatedActor(),
		record.Selection.Identity.ProviderID,
		time.Now().Add(time.Hour),
	); err != nil {
		t.Fatalf("retained interrupted reservation vanished at expiry: %v", err)
	}
}

func TestUpdateJournalPreservesWorkerSettlementAndCentralSequence(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"journal", "partial-spare", "complete-spare", "indexed", "both-corrupt"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			s := newStoreTest(t)
			identity := storeTestIdentity(t, s, "prefix")
			if err := s.createJob(storeTestRecord(t, s, &identity, "worker")); err != nil {
				t.Fatal(err)
			}
			if err := s.createJob(storeTestRecord(t, s, &identity, "unrelated")); err != nil {
				t.Fatal(err)
			}
			applying := startStoreWorkerTest(t, s)
			runStoreRegistryTest(t, s, func() error {
				return writeUpdateJournalTest(t, s, point)
			})
			reopened := reopenInterruptedStore(t, s)
			checkUpdateJournalRecovery(t, reopened, applying, point)
		})
	}
}

func startStoreWorkerTest(t *testing.T, s *store) *jobRecord {
	t.Helper()
	applying, err := s.updateJob("worker", func(current *jobRecord) error {
		current.Worker = workerIdentity{BootID: "native-boot", PID: 123, StartToken: 456}
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_APPLYING
		current.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED
		current.Receipt.NativeResult.Started = true
		current.Receipt.NativeResult.Outcome = v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_RUNNING
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return applying
}

func writeUpdateJournalTest(t *testing.T, s *store, point string) error {
	t.Helper()
	before := storeTestIndex(t, s, "worker")
	record, err := s.readRawJob("worker", before.Slot)
	if err != nil {
		return err
	}
	record.Receipt.Sequence = s.metadata.Sequence + 1
	record.NativeWaitComplete = true
	record.NativeDrainComplete = true
	record.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
	record.Receipt.NativeResult.Exited = true
	record.Receipt.NativeResult.Outcome = v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED
	record.Receipt.Output.Complete = true
	record.Receipt.Output.Truncated = true
	journal, err := s.jobJournal(storeJournalUpdate, before, record, before.Slot^1)
	if err != nil {
		return err
	}
	if err = s.beginTransaction(journal); err != nil {
		return err
	}
	if point == "journal" {
		return nil
	}
	if point == "partial-spare" || point == "both-corrupt" {
		return writeCorruptUpdateCoresTest(s, before.Slot, point)
	}
	content, err := s.encodeJob(record)
	if err != nil {
		return err
	}
	if err = storeWriteReservedAt(s.root, storeJobFilename("worker", before.Slot^1), content); err != nil {
		return err
	}
	if point == "complete-spare" {
		return nil
	}
	next := *s.metadata
	next.Jobs = append([]storeJobIndex(nil), next.Jobs...)
	for position := range next.Jobs {
		if next.Jobs[position].ID == "worker" {
			next.Jobs[position] = *journal.After
		}
	}
	next.Sequence = journal.After.Sequence
	return s.writeMetadata(&next)
}

func writeCorruptUpdateCoresTest(s *store, slot uint8, point string) error {
	if err := os.WriteFile(
		filepath.Join(s.rootPath(), storeJobFilename("worker", slot^1)),
		[]byte("partial"),
		0o600,
	); err != nil {
		return err
	}
	if point == "both-corrupt" {
		if err := os.WriteFile(
			filepath.Join(s.rootPath(), storeJobFilename("worker", slot)),
			[]byte("partial"),
			0o600,
		); err != nil {
			return err
		}
	}
	return storeSyncDirectory(s.root)
}

func checkUpdateJournalRecovery(t *testing.T, reopened *store, applying *jobRecord, point string) {
	t.Helper()
	recovered, err := reopened.readJob("worker")
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Receipt.GetSequence() <= applying.Receipt.GetSequence() {
		t.Fatal("recovery rolled sequence backward")
	}
	if point == "both-corrupt" {
		if !recovered.StorageQuarantined {
			t.Fatal("two corrupt cores retained execution authority")
		}
	} else {
		checkRecoveredWorkerSettlement(t, reopened, recovered, applying)
	}
	if _, err = reopened.updateJob("unrelated", func(current *jobRecord) error {
		current.Receipt.Output.StderrBytes++
		return nil
	}); err != nil {
		t.Fatalf("affected core disabled unrelated job: %v", err)
	}
}

func checkRecoveredWorkerSettlement(t *testing.T, reopened *store, recovered, applying *jobRecord) {
	t.Helper()
	if recovered.StorageQuarantined || recovered.WorkerNonce != applying.WorkerNonce ||
		recovered.Worker != applying.Worker {
		t.Fatal("valid old/new core lost authenticated worker continuity")
	}
	settled := settleStoreTest(t, reopened, "worker", true, true)
	if !storeSettled(settled) {
		t.Fatal("surviving worker could not publish actual wait/drain evidence")
	}
}

func TestUnknownJournalBlocksAdmissionButNotExistingSettlement(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	if err := s.createJob(storeTestRecord(t, s, &identity, "valid")); err != nil {
		t.Fatal(err)
	}
	orphan := storeTestRecord(t, s, &identity, "orphan")
	orphan.Receipt.Sequence = s.metadata.Sequence + 1
	content, err := s.encodeJob(orphan)
	if err != nil {
		t.Fatal(err)
	}
	if err = storeCreateAt(s.root, storeJobFilename("orphan", 0), content, true); err != nil {
		t.Fatal(err)
	}
	if err = storeCreateAt(s.root, storeTransaction, []byte("corrupt journal"), false); err != nil {
		t.Fatal(err)
	}
	if err = storeSyncDirectory(s.root); err != nil {
		t.Fatal(err)
	}
	reopened := reopenInterruptedStore(t, s)
	if !reopened.metadata.AdmissionBlocked {
		t.Fatal("unknown reservation did not fence new admissions")
	}
	reserved, err := reopened.findAttempt(orphan.Receipt.GetAttemptTokenDigest())
	if err != nil || !reserved.StorageQuarantined {
		t.Fatalf("authenticated orphan binding disappeared: %v", err)
	}
	if settled := settleStoreTest(t, reopened, "valid", false, false); !storeSettled(settled) {
		t.Fatal("corrupt journal prevented unrelated native settlement")
	}
	if err = reopened.createJob(storeTestRecord(t, reopened, &identity, "not-authorized")); err == nil {
		t.Fatal("unknown journal reservation allowed new admission")
	}
}

func TestRetirementJournalPreservesExpiredBindingAgainstClockRollback(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"journal", "indexed", "partial-cleanup"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			s := newStoreTest(t)
			identity := storeTestIdentity(t, s, "prefix")
			record := storeTestRecord(t, s, &identity, "retiring")
			if err := s.createJob(record); err != nil {
				t.Fatal(err)
			}
			settleStoreTest(t, s, "retiring", false, false)
			floor := time.Now().Add(time.Hour).UnixNano()
			runStoreRegistryTest(t, s, func() error {
				return writeRetirementJournalTest(t, s, floor, point)
			})
			reopened := reopenInterruptedStore(t, s)
			checkRetirementJournalRecovery(t, reopened, record, floor)
		})
	}
}

func writeRetirementJournalTest(t *testing.T, s *store, floor int64, point string) error {
	t.Helper()
	before := storeTestIndex(t, s, "retiring")
	journal := &storeJournal{
		Version:     storeFormatVersion,
		Kind:        storeJournalRetire,
		Before:      before,
		ExpiryFloor: floor,
	}
	if err := s.beginTransaction(journal); err != nil {
		return err
	}
	if point == "journal" {
		return nil
	}
	next := *s.metadata
	next.Jobs = []storeJobIndex{}
	next.ExpiryFloor = floor
	if err := s.writeMetadata(&next); err != nil {
		return err
	}
	if point == "partial-cleanup" {
		return storeRemoveAt(s.root, storeJobFilename("retiring", 0))
	}
	return nil
}

func checkRetirementJournalRecovery(t *testing.T, reopened *store, record *jobRecord, floor int64) {
	t.Helper()
	if reopened.metadata.ExpiryFloor != floor {
		t.Fatal("retirement lost durable expiry floor")
	}
	if _, err := reopened.findAttempt(record.Receipt.GetAttemptTokenDigest()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retired binding still retained: %v", err)
	}
	if err := reopened.verifyAttempt(record.Proposal.GetAttemptToken(), record.Receipt.GetIntentDigest(),
		record.Receipt.GetAuthenticatedActor(), record.Selection.Identity.ProviderID, time.Now()); err == nil {
		t.Fatal("clock rollback made retired token reusable")
	}
}

func TestEnrollmentJournalRecoversFixedAnchorBinding(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	s.mu.Lock()
	err := s.withRegistry(func() error {
		anchor, openErr := openPrefixAnchor(s, &identity, true)
		if openErr != nil {
			return openErr
		}
		object, objectErr := storeDirectoryObject(anchor.root)
		if objectErr != nil {
			return errors.Join(objectErr, anchor.Close())
		}
		prefix := storePrefixIndex{
			Prefix: identity.Prefix, Provider: identity.ProviderID, Native: identity.PrefixObject, Anchor: object,
		}
		journalErr := s.beginTransaction(
			&storeJournal{Version: storeFormatVersion, Kind: storeJournalEnroll, Prefix: &prefix},
		)
		return errors.Join(journalErr, anchor.Close())
	})
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	reopened := reopenInterruptedStore(t, s)
	if len(reopened.metadata.Prefixes) != 1 {
		t.Fatal("typed enrollment binding disappeared")
	}
	if err = reopened.enrollPrefix(&identity); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticatedRegistryQuarantinesLostCoresWithoutInventingEvidence(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	record := storeTestRecord(t, s, &identity, "lost")
	if err := s.createJob(record); err != nil {
		t.Fatal(err)
	}
	if err := s.createJob(storeTestRecord(t, s, &identity, "valid")); err != nil {
		t.Fatal(err)
	}
	for slot := range uint8(2) {
		if err := os.WriteFile(
			filepath.Join(s.rootPath(), storeJobFilename("lost", slot)),
			[]byte("corrupt"),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
	}
	reopened := reopenInterruptedStore(t, s)
	lost, err := reopened.findAttempt(record.Receipt.GetAttemptTokenDigest())
	if err != nil {
		t.Fatal(err)
	}
	if !lost.StorageQuarantined || !lost.Receipt.GetStorageQuarantined() ||
		!lost.Receipt.GetActiveBarrier() || !lost.Receipt.GetContinuingEffectsUnknown() {
		t.Fatal("lost core did not retain explicit fail-closed quarantine")
	}
	if lost.Proposal != nil || lost.Receipt.GetSelection() != nil || lost.Receipt.GetIdentity().GetCodeDigest() != "" ||
		lost.Receipt.GetIdentity().GetConfigDigest() != "" || lost.Receipt.GetIdentity().GetExecutionProfileId() != "" {
		t.Fatal("registry-only recovery fabricated unknown execution or approval evidence")
	}
	if lost.Receipt.GetRef().GetJobId() != "lost" ||
		lost.Receipt.GetIntentDigest() != record.Receipt.GetIntentDigest() ||
		lost.Receipt.GetIdentity().GetProviderInstanceId() != identity.ProviderID {
		t.Fatal("registry-only quarantine lost authenticated identity binding")
	}
	if err = reopened.clearPrefix(lost); err == nil {
		t.Fatal("quarantine released native barrier without evidence")
	}
	settleStoreTest(t, reopened, "valid", false, false)
}
