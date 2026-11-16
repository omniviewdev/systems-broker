//go:build darwin || linux

package packageowner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func TestWorkerJournalUsesLatestDurableSequenceAfterListenerRecovery(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "worker-sequence")
	record.FenceGeneration, record.Receipt.ActiveBarrier = 7, true
	if err := state.createJob(record); err != nil {
		t.Fatal(err)
	}
	admitted, err := state.readJob(record.Receipt.GetRef().GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := nativeWorkerIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := claimWorker(state, admitted, identity)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = claimWorker(state, admitted, identity); err == nil {
		t.Fatal("second invocation claimed an already-owned native operation")
	}
	listener, err := openStore(state.rootPath(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	recovered, err := listener.updateJob(record.Receipt.GetRef().GetJobId(), func(current *jobRecord) error {
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE
		current.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED
		current.Receipt.AmbiguityReason = "listener temporarily lost authenticated continuity"
		current.Receipt.Verification.Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNAVAILABLE
		current.Receipt.Verification.Reason = "independent listener observation"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = recordWorkerNativeStart(state, claimed, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	updated, err := mutateWorkerJob(state, claimed, func(current *jobRecord) {
		applyWorkerNativeResult(current, homebrewexec.ExecutionResult{
			Started: true, Exited: true, ExitCode: 7, StreamsDrained: true,
		}, &v1.PackageJobOutput{Complete: true, Truncated: true})
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Receipt.GetSequence() <= recovered.Receipt.GetSequence() ||
		updated.Receipt.GetSequence() <= claimed.Receipt.GetSequence() {
		t.Fatal("worker overwrote a newer cross-process receipt sequence")
	}
	if updated.Receipt.GetVerification().
		GetStatus() !=
		v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNAVAILABLE ||
		updated.Receipt.GetVerification().GetReason() != "independent listener observation" {
		t.Fatal("worker overwrote independent receipt facets from a newer durable record")
	}
	if updated.Native != identity ||
		updated.Receipt.GetNativeResult().GetOutcome() != v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_FAILED ||
		!updated.NativeWaitComplete ||
		!updated.NativeDrainComplete ||
		!updated.Receipt.GetActiveBarrier() {
		t.Fatal("worker lost actual birth, native failure, wait/drain proof or uncleared barrier")
	}
	latest, err := listener.readJob(record.Receipt.GetRef().GetJobId())
	if err != nil || latest.Receipt.GetSequence() != updated.Receipt.GetSequence() || latest.Native != identity {
		t.Fatal("independent store handle did not observe fsynced worker evidence")
	}
}

func TestWorkerRejectsChangedOrAlreadySettledDurableOwnership(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "worker-ownership")
	record.FenceGeneration, record.Receipt.ActiveBarrier = 9, true
	if err := state.createJob(record); err != nil {
		t.Fatal(err)
	}
	record, err := state.readJob(record.Receipt.GetRef().GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := nativeWorkerIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := claimWorker(state, record, identity)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*jobRecord){
		func(value *jobRecord) { value.Worker.StartToken++ },
		func(value *jobRecord) { value.WorkerNonce += "changed" },
		func(value *jobRecord) { value.FenceGeneration++ },
		func(value *jobRecord) { value.Config.AllowFormulaUpgrades = false },
	} {
		changed := workerCloneRecord(claimed)
		mutate(changed)
		if _, err = mutateWorkerJob(state, changed, func(current *jobRecord) {
			current.Receipt.AmbiguityReason = "must not persist"
		}); err == nil {
			t.Fatal("changed worker bootstrap, birth, fence or policy published a receipt")
		}
	}
	if _, err = state.updateJob(record.Receipt.GetRef().GetJobId(), func(current *jobRecord) error {
		current.Receipt.ActiveBarrier = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = mutateWorkerJob(state, claimed, func(current *jobRecord) {
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_APPLYING
	}); err == nil {
		t.Fatal("worker resumed an operation after durable barrier ownership ended")
	}
}

func TestWorkerAdmissionSealedBindings(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "worker-admission")
	record.Proposal.Identity.Owner.PolicyRevision = strings.Repeat("c", 64)
	record.Selection.Identity.ControlsReviewed = true
	record.Proposal.Identity = ownerExecutionIdentity(
		record.Proposal.GetIdentity().GetOwner(),
		&record.Selection.Identity,
		&record.Config,
	)
	record.Proposal.EffectEnvelope = nativeEffectEnvelope(&record.Selection.Identity.Git)
	record.Receipt.Identity = proto.CloneOf(record.Proposal.GetIdentity())
	digest, err := proposalIntentDigest(record.Proposal)
	if err != nil {
		t.Fatal(err)
	}
	record.Proposal.IntentDigest, record.Receipt.IntentDigest = digest, digest
	record.Proposal.RequiredConfirmationPhrase = "UPGRADE " + record.Selection.FullName + " " + digest
	record.Proposal.AttemptToken, err = state.issueAttempt(digest, record.Receipt.GetAuthenticatedActor(),
		record.Selection.Identity.ProviderID, time.Unix(0, record.Proposal.GetAttemptTokenExpiresUnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	record.Receipt.AttemptTokenDigest = attemptDigest(record.Proposal.GetAttemptToken())
	record.FenceGeneration, record.Receipt.ActiveBarrier = 11, true
	record.WorkerSocket = filepath.Join(transportTestDirectory(t), "w-0123456789abcdef01234567.sock")
	jobID := record.Receipt.GetRef().GetJobId()
	if err = validateWorkerAdmission(state, record, jobID); err != nil {
		t.Fatal(err)
	}
	mutations := []func(*jobRecord){
		func(value *jobRecord) { value.StorageQuarantined = true },
		func(value *jobRecord) { value.Receipt.AuthenticatedActor = "native-uid:0" },
		func(value *jobRecord) { value.Selection.Identity.UID++ },
		func(value *jobRecord) { value.Selection.Identity.GID++ },
		func(value *jobRecord) { value.Selection.Identity.CredentialsKnown = false },
		func(value *jobRecord) { value.Selection.Identity.ControlsReviewed = false },
		func(value *jobRecord) { value.Selection.Identity.CodeDigest = strings.Repeat("d", 64) },
		func(value *jobRecord) { value.Config.AllowFormulaUpgrades = false },
		func(value *jobRecord) { value.Config.AllowQueries = false },
		func(value *jobRecord) { value.Config.GitTrustPolicy = "" },
		func(value *jobRecord) { value.Config.GitTrustPolicy = "unknown" },
		func(value *jobRecord) { value.Config.GitTrustPolicy = homebrewexec.GitTrustDarwinAdmin },
		func(value *jobRecord) { value.Selection.Identity.Git.TrustPolicy = homebrewexec.GitTrustDarwinAdmin },
		func(value *jobRecord) { value.Selection.Identity.Git.AuthorityDigest = strings.Repeat("d", 64) },
		func(value *jobRecord) { value.Selection.Identity.Git.SelectionDigest = strings.Repeat("d", 64) },
		func(value *jobRecord) { value.Selection.Kind = "cask" },
		func(value *jobRecord) { value.Selection.CurrentVersion += "_changed" },
		func(value *jobRecord) { value.Receipt.Selection.CanonicalName = "other/tap/formula" },
		func(value *jobRecord) { value.Proposal.ObservedInstalledVersions[0] += "_changed" },
		func(value *jobRecord) { value.Proposal.EffectEnvelope.Scripts.Disclosure = "effects are contained" },
		func(value *jobRecord) { value.Proposal.RequiredConfirmationPhrase = "UPGRADE" },
		func(value *jobRecord) { value.Receipt.Identity.ContextDigest = strings.Repeat("d", 64) },
		func(value *jobRecord) { value.Receipt.Ref.StoreEpoch = strings.Repeat("d", 64) },
		func(value *jobRecord) { value.Receipt.ActiveBarrier = false },
		func(value *jobRecord) { value.FenceGeneration = 0 },
		func(value *jobRecord) { value.Receipt.CreatedUnixNano = value.Proposal.GetExpiresUnixNano() },
	}
	for index, mutate := range mutations {
		changed := workerCloneRecord(record)
		mutate(changed)
		if validateWorkerAdmission(state, changed, jobID) == nil {
			t.Fatalf("worker admitted changed actor, policy, identity, target or approval binding %d", index)
		}
	}
	unreviewed := workerCloneRecord(record)
	unreviewed.Selection.Identity.ControlsReviewed = false
	unreviewed.Proposal.Identity = ownerExecutionIdentity(
		unreviewed.Proposal.GetIdentity().GetOwner(),
		&unreviewed.Selection.Identity,
		&unreviewed.Config,
	)
	unreviewed.Receipt.Identity = proto.CloneOf(unreviewed.Proposal.GetIdentity())
	digest, err = proposalIntentDigest(unreviewed.Proposal)
	if err != nil {
		t.Fatal(err)
	}
	unreviewed.Proposal.IntentDigest, unreviewed.Receipt.IntentDigest = digest, digest
	unreviewed.Proposal.RequiredConfirmationPhrase = "UPGRADE " + unreviewed.Selection.FullName + " " + digest
	unreviewed.Proposal.AttemptToken, err = state.issueAttempt(digest, unreviewed.Receipt.GetAuthenticatedActor(),
		unreviewed.Selection.Identity.ProviderID, time.Unix(0, unreviewed.Proposal.GetAttemptTokenExpiresUnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	unreviewed.Receipt.AttemptTokenDigest = attemptDigest(unreviewed.Proposal.GetAttemptToken())
	if validateWorkerAdmission(state, unreviewed, jobID) == nil {
		t.Fatal("correctly rebound owner-approved code digest authorized an unreviewed native execution profile")
	}
}
