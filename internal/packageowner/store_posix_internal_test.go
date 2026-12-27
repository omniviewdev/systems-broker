//go:build darwin || linux

package packageowner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func newStoreTest(t *testing.T) *store {
	t.Helper()
	if os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("native owner deliberately rejects root or differing credentials")
	}

	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	s, err := openStore(filepath.Join(parent, "owner"), true)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	return s
}

func storeTestIdentity(t *testing.T, s *store, name string) homebrewexec.Identity {
	t.Helper()
	prefix := filepath.Join(filepath.Dir(s.directory), name)
	if err := os.Mkdir(prefix, 0o755); err != nil {
		t.Fatal(err)
	}

	return homebrewexec.Identity{
		ProviderID: "provider-" + name, Prefix: prefix, UID: uint32(os.Getuid()), GID: uint32(os.Getgid()),
		Profile: "reviewed-test-profile", CodeDigest: strings.Repeat("a", 64), ConfigDigest: strings.Repeat("b", 64),
		PrefixObject: storeNativeObjectForTest(t, prefix),
	}
}

func storeTestRecord(t *testing.T, s *store, identity *homebrewexec.Identity, id string) *jobRecord {
	t.Helper()
	expires := time.Now().Add(5 * time.Minute)
	intent := strings.Repeat("d", 64)
	actor := fmt.Sprintf("native-uid:%d", os.Getuid())
	token, err := s.issueAttempt(intent, actor, identity.ProviderID, expires)
	if err != nil {
		t.Fatal(err)
	}

	execution := &v1.PackageExecutionIdentity{
		Owner: s.ownerIdentity(), ProviderInstanceId: identity.ProviderID, EngineKind: "homebrew",
		ExecutionProfileId: identity.Profile, CodeDigest: identity.CodeDigest, ConfigDigest: identity.ConfigDigest,
	}
	selection := &v1.PackageUpdateRef{
		ProviderInstanceId: identity.ProviderID, SnapshotId: "native-snapshot",
		NativeKind: v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA, CanonicalName: "fixture",
	}
	owner := s.ownerIdentity()
	return &jobRecord{
		Receipt: &v1.PackageJobReceipt{
			Ref: &v1.PackageJobRef{
				OwnerId:    owner.GetOwnerId(),
				StoreEpoch: owner.GetStoreEpoch(),
				JobId:      id,
			},
			IntentDigest:       intent,
			AttemptTokenDigest: attemptDigest(token),
			Identity:           execution,
			Selection:          selection,
			CreatedUnixNano:    time.Now().UnixNano(),
			Phase:              v1.PackageJobPhase_PACKAGE_JOB_PHASE_ADMITTED,
			Submission:         v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED,
			NativeResult: &v1.PackageNativeResult{
				Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_NOT_STARTED,
			},
			Output:                      &v1.PackageJobOutput{},
			AttemptTokenExpiresUnixNano: expires.UnixNano(),
			AuthenticatedActor:          actor,
		},
		Proposal: &v1.PackageUpgradeProposal{
			ProposalId:                  "proposal-" + id,
			IntentDigest:                intent,
			Identity:                    proto.CloneOf(execution),
			Selection:                   proto.CloneOf(selection),
			AttemptToken:                token,
			AttemptTokenExpiresUnixNano: expires.UnixNano(),
			AuthenticatedActor:          actor,
		},
		Selection: homebrewexec.Selection{
			Identity: *identity, Name: "fixture", FullName: "fixture", Kind: "formula", CurrentVersion: "2",
			InstalledVersions: []string{"1"}, DefinitionDigest: strings.Repeat("e", 64),
		},
		Config:      homebrewexec.Config{Prefix: identity.Prefix, ExpectedCodeDigest: identity.CodeDigest},
		WorkerNonce: strings.Repeat("f", 64), WorkerSocket: filepath.Join(filepath.Dir(s.directory), "worker.sock"),
	}
}

func settleStoreTest(t *testing.T, s *store, id string, started, truncated bool) *jobRecord {
	t.Helper()
	record, err := s.updateJob(id, func(current *jobRecord) error {
		current.NativeWaitComplete = true
		current.NativeDrainComplete = true
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
		current.Receipt.Output.Complete = true
		current.Receipt.Output.Truncated = truncated
		if started {
			current.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED
			current.Receipt.NativeResult.Started = true
			current.Receipt.NativeResult.Exited = true
			current.Receipt.NativeResult.Outcome = v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return record
}

func TestStoreStableIdentityAndSeparateListenerLock(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := s.ownerIdentity()
	identity.OwnerId = "changed-copy"
	if s.ownerIdentity().GetOwnerId() == identity.GetOwnerId() {
		t.Fatal("owner identity aliases durable state")
	}

	listener, err := s.lockListener()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	workerStore, err := openStore(s.rootPath(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workerStore.Close() }()
	if !proto.Equal(s.ownerIdentity(), workerStore.ownerIdentity()) {
		t.Fatal("opening worker store changed owner epoch")
	}

	if duplicate, lockErr := workerStore.lockListener(); lockErr == nil {
		_ = duplicate.Close()
		t.Fatal("second listener acquired permanent lock")
	}
}

func TestStoreNeverReinitializesLostOrCorruptEpoch(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	path := s.rootPath()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(path, storeMetadataName), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	if reopened, err := openStore(path, true); err == nil {
		_ = reopened.Close()
		t.Fatal("corrupt store was reinitialized")
	}

	empty := filepath.Join(filepath.Dir(path), "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}

	if reopened, err := openStore(empty, true); err == nil {
		_ = reopened.Close()
		t.Fatal("existing empty namespace was silently assigned a new epoch")
	}

	missing := filepath.Join(filepath.Dir(path), "lost")
	if reopened, err := openStore(missing, false); err == nil {
		_ = reopened.Close()
		t.Fatal("worker recreated absent state")
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worker changed missing namespace: %v", err)
	}
}

func TestStoreRejectsUnsafeNativeObjects(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"mode", "symlink", "hardlink", "listener-replaced"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			path := replaceStoreTestObject(t, kind)

			if reopened, err := openStore(path, true); err == nil {
				_ = reopened.Close()
				t.Fatal("unsafe native store object was accepted")
			}
		})
	}
}

func replaceStoreTestObject(t *testing.T, kind string) string {
	t.Helper()
	s := newStoreTest(t)
	path := s.rootPath()
	metadata := filepath.Join(path, storeMetadataName)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	switch kind {
	case "mode":
		if err := os.Chmod(metadata, 0o640); err != nil {
			t.Fatal(err)
		}
	case "symlink":
		outside := filepath.Join(filepath.Dir(path), "outside")
		if err := os.Rename(metadata, outside); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, metadata); err != nil {
			t.Fatal(err)
		}
	case "hardlink":
		if err := os.Link(metadata, filepath.Join(filepath.Dir(path), "linked")); err != nil {
			t.Fatal(err)
		}
	case "listener-replaced":
		lock := filepath.Join(path, storeListenerLock)
		if err := os.Rename(lock, filepath.Join(filepath.Dir(path), "old-lock")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// countOutputByte adds one byte to the receipt of the job. The file lock is not
// fair: on a slow disk one writer can hold it for the complete wait of the other.
// That is a refusal and not a lost update, so it is tried again.
func countOutputByte(writer *store, attempts int) error {
	var err error
	for range attempts {
		_, err = writer.updateJob("job", func(current *jobRecord) error {
			current.Receipt.Output.StdoutBytes++
			return nil
		})
		if _, busy := errors.AsType[*storeLockBusyError](err); !busy {
			return err
		}
	}
	return err
}

func TestStoreCrossProcessDescriptionsPreserveLatestSequence(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	record := storeTestRecord(t, s, &identity, "job")
	if err := s.createJob(record); err != nil {
		t.Fatal(err)
	}
	other, err := openStore(s.rootPath(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()

	const updates = 12
	failures := make(chan error, 2)
	var writers sync.WaitGroup
	for _, writer := range []*store{s, other} {
		writers.Go(func() {
			for range updates {
				if updateErr := countOutputByte(writer, updates); updateErr != nil {
					failures <- updateErr
					return
				}
			}
		})
	}
	writers.Wait()
	close(failures)
	for failure := range failures {
		t.Fatal(failure)
	}
	latest, err := other.readJob("job")
	if err != nil {
		t.Fatal(err)
	}
	if latest.Receipt.GetOutput().GetStdoutBytes() != 2*updates || latest.Receipt.GetSequence() != 1+2*updates {
		t.Fatalf("lost durable update: %v", latest.Receipt)
	}

	latest.Receipt.Output.StdoutBytes = 0
	latest.Selection.InstalledVersions[0] = "mutated-copy"
	fresh, err := s.readJob("job")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Receipt.GetOutput().GetStdoutBytes() != 2*updates || fresh.Selection.InstalledVersions[0] != "1" {
		t.Fatal("readJob aliases stored record")
	}
}

func TestStoreReservesAdmissionAndRejectsOversizeBeforeMutation(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	for index := range storeMaxAdmitted {
		if err := s.createJob(storeTestRecord(t, s, &identity, fmt.Sprintf("job-%d", index))); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.createJob(storeTestRecord(t, s, &identity, "over-capacity")); err == nil {
		t.Fatal("unresolved admission capacity was exceeded")
	}
	settleStoreTest(t, s, "job-0", false, false)
	oversize := storeTestRecord(t, s, &identity, "oversize")
	oversize.Proposal.RequiredConfirmationPhrase = strings.Repeat("x", storeRecordBytes)
	if err := s.createJob(oversize); err == nil {
		t.Fatal("oversize admission accepted")
	}
	valid := storeTestRecord(t, s, &identity, "valid")
	if err := s.createJob(valid); err != nil {
		t.Fatalf("bounded rejection poisoned store: %v", err)
	}
	if err := s.createJob(valid); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate admission: %v", err)
	}
	if _, err := s.readJob("absent"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing job: %v", err)
	}
}

func TestStoreNativeChildIsFixedAndPrivate(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	if err := os.Mkdir(filepath.Join(s.rootPath(), "native"), 0o700); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(s.rootPath(), false)
	if err != nil {
		t.Fatal(err)
	}
	if err = reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(s.rootPath(), "arbitrary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if invalid, openErr := openStore(s.rootPath(), false); openErr == nil {
		_ = invalid.Close()
		t.Fatal("arbitrary store sibling accepted")
	}
}

func TestStorePerJobLockIsCrossDescription(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	if err := s.createJob(storeTestRecord(t, s, &identity, "job")); err != nil {
		t.Fatal(err)
	}
	file, err := storeLockAt(s.root, storeJobLockname("job"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	second, _, err := storeOpenPrivateAt(s.root, storeJobLockname("job"), unix.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if err = storeFlock(second, 0); err == nil {
		t.Fatal("separate descriptor bypassed per-job lock")
	}
}

func TestStoreNeverOverwritesPositiveNativeEvidence(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	if err := s.createJob(storeTestRecord(t, s, &identity, "job")); err != nil {
		t.Fatal(err)
	}
	settled := settleStoreTest(t, s, "job", true, true)
	if _, err := s.updateJob("job", func(current *jobRecord) error {
		current.NativeWaitComplete = false
		current.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED
		current.Receipt.NativeResult.Started = false
		return nil
	}); err == nil {
		t.Fatal("stale listener erased positive native evidence")
	}
	latest, err := s.readJob("job")
	if err != nil {
		t.Fatal(err)
	}
	if latest.Receipt.GetSequence() != settled.Receipt.GetSequence() || !storeNativeSettled(latest) {
		t.Fatal("rejected mutation still changed durable receipt")
	}
}

func TestStoreReservesAll128RetainedPromises(t *testing.T) {
	t.Parallel()
	s := newStoreTest(t)
	identity := storeTestIdentity(t, s, "prefix")
	for index := range storeMaxJobs {
		id := fmt.Sprintf("job-%d", index)
		record := storeTestRecord(t, s, &identity, id)
		expires := time.Now().Add(time.Hour)
		token, err := s.issueAttempt(record.Receipt.GetIntentDigest(), record.Receipt.GetAuthenticatedActor(),
			identity.ProviderID, expires)
		if err != nil {
			t.Fatal(err)
		}
		record.Proposal.AttemptToken = token
		record.Proposal.AttemptTokenExpiresUnixNano = expires.UnixNano()
		record.Receipt.AttemptTokenDigest = attemptDigest(token)
		record.Receipt.AttemptTokenExpiresUnixNano = expires.UnixNano()
		if err = s.createJob(record); err != nil {
			t.Fatalf("retained job %d: %v", index, err)
		}
		settleStoreTest(t, s, id, false, false)
	}
	if err := s.createJob(storeTestRecord(t, s, &identity, "over-limit")); err == nil {
		t.Fatal("live token promise was evicted above 128 retained jobs")
	}
	retained, err := s.listJobs()
	if err != nil {
		t.Fatal(err)
	}
	if len(retained) != storeMaxJobs {
		t.Fatalf("retained %d jobs, want %d", len(retained), storeMaxJobs)
	}
}
