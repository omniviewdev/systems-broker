package packageowner

import (
	"bytes"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func TestWorkerTargetVerificationUsesExactNativeEvidence(t *testing.T) {
	t.Parallel()
	selection := workerTestRecord().Selection
	start := time.Unix(1_800_000_000, 0)
	tests := []struct {
		name     string
		identity homebrewexec.Identity
		entries  []homebrewexec.Entry
		status   v1.PackageVerificationStatus
		after    []string
	}{
		{
			name:     "exact candidate",
			identity: selection.Identity,
			entries: []homebrewexec.Entry{
				{
					Name:              selection.Name,
					FullName:          selection.FullName,
					Kind:              "formula",
					InstalledVersions: []string{"1.0", "2.0_1"},
				},
			},
			status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_VERIFIED,
			after:  []string{"1.0", "2.0_1"},
		},
		{
			name:     "no lexical ordering",
			identity: selection.Identity,
			entries: []homebrewexec.Entry{
				{
					Name:              selection.Name,
					FullName:          selection.FullName,
					Kind:              "formula",
					InstalledVersions: []string{"99.0"},
				},
			},
			status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED,
			after:  []string{"99.0"},
		},
		{
			name:     "revision not invented",
			identity: selection.Identity,
			entries: []homebrewexec.Entry{
				{
					Name:              selection.Name,
					FullName:          selection.FullName,
					Kind:              "formula",
					InstalledVersions: []string{"2.0"},
				},
			},
			status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED,
			after:  []string{"2.0"},
		},
		{
			name:     "different tap is not target",
			identity: selection.Identity,
			entries: []homebrewexec.Entry{
				{
					Name:              selection.Name,
					FullName:          "other/tap/" + selection.Name,
					Kind:              "formula",
					InstalledVersions: []string{"2.0_1"},
				},
			},
			status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED,
		},
		{
			name:     "cask is not formula",
			identity: selection.Identity,
			entries: []homebrewexec.Entry{
				{
					Name:              selection.Name,
					FullName:          selection.FullName,
					Kind:              "cask",
					InstalledVersions: []string{"2.0_1"},
				},
			},
			status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED,
		},
		{
			name:     "name identity mismatch",
			identity: selection.Identity,
			entries: []homebrewexec.Entry{
				{Name: "alias", FullName: selection.FullName, Kind: "formula", InstalledVersions: []string{"2.0_1"}},
			},
			status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNAVAILABLE,
		},
		{
			name:     "native identity changed",
			identity: homebrewexec.Identity{},
			entries: []homebrewexec.Entry{
				{
					Name:              selection.Name,
					FullName:          selection.FullName,
					Kind:              "formula",
					InstalledVersions: []string{"2.0_1"},
				},
			},
			status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNAVAILABLE,
		},
		{name: "duplicate exact target", identity: selection.Identity,
			entries: []homebrewexec.Entry{
				{
					Name:              selection.Name,
					FullName:          selection.FullName,
					Kind:              "formula",
					InstalledVersions: []string{"2.0_1"},
				},
				{
					Name:              selection.Name,
					FullName:          selection.FullName,
					Kind:              "formula",
					InstalledVersions: []string{"2.0_1"},
				},
			}, status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNAVAILABLE},
		{
			name:     "absent target",
			identity: selection.Identity,
			status:   v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			snapshot := &homebrewexec.Snapshot{
				Identity: test.identity,
				Entries:  test.entries,
				Start:    start,
				End:      start.Add(time.Second),
			}
			result := verifyWorkerTarget(&selection, snapshot)
			if result.GetStatus() != test.status || !slices.Equal(result.GetAfterInstalledVersions(), test.after) {
				t.Fatalf(
					"verification = %v, after = %v; want %v, %v",
					result.GetStatus(),
					result.GetAfterInstalledVersions(),
					test.status,
					test.after,
				)
			}
			if !slices.Equal(result.GetBeforeInstalledVersions(), selection.InstalledVersions) ||
				result.GetExpectedCurrentVersion() != selection.CurrentVersion ||
				result.GetReason() == "" {
				t.Fatal("verification lost before, exact expected candidate or bounded explanation")
			}
		})
	}
}

func TestWorkerTargetRejectsInvalidObservation(t *testing.T) {
	t.Parallel()
	selection := workerTestRecord().Selection
	start := time.Unix(1_800_000_000, 0)
	for _, snapshot := range []*homebrewexec.Snapshot{
		nil,
		{Identity: selection.Identity},
		{Identity: selection.Identity, Start: start, End: start.Add(-time.Second)},
	} {
		if result := verifyWorkerTarget(
			&selection,
			snapshot,
		); result.GetStatus() != v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNAVAILABLE {
			t.Fatal("invalid fresh observation became target evidence")
		}
	}
}

func TestWorkerNativeSettlementKeepsFacetsIndependent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		result     homebrewexec.ExecutionResult
		outcome    v1.PackageNativeOutcome
		submission v1.PackageJobSubmission
		settled    bool
	}{
		{
			name:       "proven no start",
			result:     homebrewexec.ExecutionResult{ExitCode: -1, OutputComplete: true},
			outcome:    v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_NOT_STARTED,
			submission: v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED,
			settled:    true,
		},
		{
			name:       "success with diagnostic drops",
			result:     homebrewexec.ExecutionResult{Started: true, Exited: true, ExitCode: 0, StreamsDrained: true},
			outcome:    v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED,
			submission: v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED,
			settled:    true,
		},
		{
			name:       "native failure",
			result:     homebrewexec.ExecutionResult{Started: true, Exited: true, ExitCode: 7, StreamsDrained: true},
			outcome:    v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_FAILED,
			submission: v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED,
			settled:    true,
		},
		{
			name: "native signal",
			result: homebrewexec.ExecutionResult{
				Started:        true,
				Exited:         true,
				ExitCode:       -1,
				Signal:         "terminated",
				StreamsDrained: true,
			},
			outcome:    v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_FAILED,
			submission: v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED,
			settled:    true,
		},
		{
			name:       "unknown wait",
			result:     homebrewexec.ExecutionResult{Started: true, ExitCode: -1},
			outcome:    v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE,
			submission: v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED,
		},
		{
			name:       "unknown native pipe EOF",
			result:     homebrewexec.ExecutionResult{Started: true, Exited: true, ExitCode: 0},
			outcome:    v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED,
			submission: v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			record := workerTestRecord()
			record.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
			record.Receipt.Verification = &v1.PackageTargetVerification{
				Status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED,
			}
			diagnostics := &workerDiagnostics{}
			output := diagnostics.finish(test.result)
			applyWorkerNativeResult(record, test.result, output)
			if record.Receipt.GetNativeResult().GetOutcome() != test.outcome ||
				record.Receipt.GetSubmission() != test.submission ||
				storeSettled(record) != test.settled {
				t.Fatalf(
					"native state = %v, submission = %v, settled = %v",
					record.Receipt.GetNativeResult(),
					record.Receipt.GetSubmission(),
					storeSettled(record),
				)
			}
			if record.Receipt.GetVerification().
				GetStatus() !=
				v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED {
				t.Fatal("native completion invented target verification")
			}
			if record.Receipt.GetContinuingEffectsUnknown() != test.result.Started {
				t.Fatal("native command completion falsely proved cessation of independent scripts")
			}
			if test.result.Exited && test.result.ExitCode >= 0 && record.Receipt.GetNativeResult().ExitCode == nil {
				t.Fatal("known native exit code became absent")
			}
		})
	}
	record := workerTestRecord()
	applyWorkerNativeResult(
		record,
		homebrewexec.ExecutionResult{Started: true, Exited: true, ExitCode: 7, StreamsDrained: true},
		&v1.PackageJobOutput{Complete: true},
	)
	now := time.Now()
	record.Receipt.Verification = verifyWorkerTarget(&record.Selection, &homebrewexec.Snapshot{
		Identity: record.Selection.Identity,
		Start:    now,
		End:      now,
		Entries: []homebrewexec.Entry{
			{
				Name:              record.Selection.Name,
				FullName:          record.Selection.FullName,
				Kind:              "formula",
				InstalledVersions: []string{record.Selection.CurrentVersion},
			},
		},
	})
	if record.Receipt.GetNativeResult().GetOutcome() != v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_FAILED ||
		record.Receipt.GetVerification().
			GetStatus() !=
			v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_VERIFIED {
		t.Fatal("successful exact target observation hid independent native failure")
	}
}

func TestWorkerDiagnosticPressureNeverBlocksOrLeaksOutput(t *testing.T) {
	t.Parallel()
	diagnostics := &workerDiagnostics{}
	stdout, stderr := diagnostics.writers()
	payload := bytes.Repeat([]byte("private-native-output\x00\x1b"), workerDiagnosticBytes/8)
	var writers sync.WaitGroup
	writers.Add(2)
	go func() { defer writers.Done(); _, _ = stdout.Write(payload) }()
	go func() { defer writers.Done(); _, _ = stderr.Write(payload) }()
	writers.Wait()
	result := homebrewexec.ExecutionResult{
		Started:        true,
		Exited:         true,
		StreamsDrained: true,
		StdoutBytes:    uint64(len(payload)),
		StderrBytes:    uint64(len(payload)),
	}
	output := diagnostics.finish(result)
	if output.GetRetainedBytes() != workerDiagnosticBytes ||
		output.GetDiscardedBytes() != uint64(len(payload))*2-workerDiagnosticBytes ||
		!output.GetTruncated() ||
		!output.GetComplete() {
		t.Fatalf("bounded diagnostic receipt = %v", output)
	}
	if count, err := stdout.Write(payload); err != nil || count != len(payload) {
		t.Fatal("sealed diagnostic sink stopped native delivery")
	}
	if again := diagnostics.finish(result); !proto.Equal(output, again) {
		t.Fatal("late diagnostic delivery changed settled output evidence")
	}
	encoded, err := proto.Marshal(output)
	if err != nil || bytes.Contains(encoded, []byte("private-native-output")) {
		t.Fatal("raw native diagnostics entered normal receipt")
	}
	if workerOutputSum(math.MaxUint64, 1) != math.MaxUint64 {
		t.Fatal("native output count wrapped")
	}
}

func TestWorkerDiagnosticsCountNativeBytesNotSinkCallbacks(t *testing.T) {
	t.Parallel()
	diagnostics := &workerDiagnostics{}
	stdout, _ := diagnostics.writers()
	_, _ = stdout.Write([]byte("kept"))
	result := homebrewexec.ExecutionResult{
		Started:        true,
		Exited:         true,
		StreamsDrained: true,
		StdoutBytes:    1000,
		StderrBytes:    700,
	}
	output := diagnostics.finish(result)
	if output.GetStdoutBytes() != 1000 || output.GetStderrBytes() != 700 || output.GetRetainedBytes() != 4 ||
		output.GetDiscardedBytes() != 1696 ||
		!output.GetComplete() ||
		!output.GetTruncated() {
		t.Fatalf("native totals were inferred from capped sink callbacks: %v", output)
	}
}

func TestWorkerSealedBindingAllowsOnlyReceiptEvolution(t *testing.T) {
	t.Parallel()
	admitted := workerTestRecord()
	current := workerCloneRecord(admitted)
	current.Receipt.Sequence++
	current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE
	current.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED
	current.Receipt.AmbiguityReason = "listener lost continuity"
	current.Receipt.RecoveryReason = "listener restarted"
	if !sameWorkerBinding(current, admitted) {
		t.Fatal("receipt evolution prevented worker from publishing actual later evidence")
	}
	mutations := []func(*jobRecord){
		func(record *jobRecord) { record.StorageQuarantined = true },
		func(record *jobRecord) { record.WorkerNonce += "x" },
		func(record *jobRecord) { record.WorkerSocket += "x" },
		func(record *jobRecord) { record.FenceGeneration++ },
		func(record *jobRecord) { record.Config.AllowFormulaUpgrades = false },
		func(record *jobRecord) { record.Config.GitTrustPolicy = homebrewexec.GitTrustDarwinAdmin },
		func(record *jobRecord) { record.Selection.Identity.Git.TrustPolicy = homebrewexec.GitTrustDarwinAdmin },
		func(record *jobRecord) { record.Selection.Identity.Git.AuthorityDigest = "changed" },
		func(record *jobRecord) { record.Selection.Identity.Git.SelectionDigest = "changed" },
		func(record *jobRecord) { record.Selection.CurrentVersion = "99" },
		func(record *jobRecord) { record.Selection.InstalledVersions[0] = "99" },
		func(record *jobRecord) { record.Selection.Identity.CodeDigest = "other" },
		func(record *jobRecord) { record.Receipt.AuthenticatedActor = "other" },
		func(record *jobRecord) { record.Receipt.Ref.StoreEpoch = "other" },
		func(record *jobRecord) { record.Receipt.AttemptTokenDigest = "other" },
		func(record *jobRecord) { record.Proposal.DefinitionDigest = "other" },
	}
	for index, mutate := range mutations {
		changed := workerCloneRecord(admitted)
		mutate(changed)
		if sameWorkerBinding(changed, admitted) {
			t.Fatalf("sealed binding mutation %d was accepted", index)
		}
	}
}

func TestWorkerRecoveryMACBindsOperationStorePrefixFenceAndBirth(t *testing.T) {
	t.Parallel()
	record := workerTestRecord()
	challenge := bytes.Repeat([]byte{0x42}, workerChallengeBytes)
	base := workerRecoveryMAC(record, "probe-request", challenge)
	if base != workerRecoveryMAC(record, "probe-request", challenge) ||
		base == workerRecoveryMAC(record, "probe-response", challenge) {
		t.Fatal("recovery proof is unstable or permits reflected request proof")
	}
	mutations := []func(*jobRecord){
		func(value *jobRecord) { value.Receipt.Ref.OwnerId = "other" },
		func(value *jobRecord) { value.Receipt.Ref.StoreEpoch = "other" },
		func(value *jobRecord) { value.Receipt.Ref.JobId = "other" },
		func(value *jobRecord) { value.Receipt.IntentDigest = "other" },
		func(value *jobRecord) { value.Selection.Identity.ProviderID = "other" },
		func(value *jobRecord) { value.Selection.Identity.Prefix = "/other" },
		func(value *jobRecord) { value.Selection.Identity.CodeDigest = "other" },
		func(value *jobRecord) { value.Selection.Identity.ConfigDigest = "other" },
		func(value *jobRecord) { value.Config.GitTrustPolicy = homebrewexec.GitTrustDarwinAdmin },
		func(value *jobRecord) { value.Selection.Identity.Git.TrustPolicy = homebrewexec.GitTrustDarwinAdmin },
		func(value *jobRecord) { value.Selection.Identity.Git.AuthorityDigest = "other" },
		func(value *jobRecord) { value.Selection.Identity.Git.SelectionDigest = "other" },
		func(value *jobRecord) { value.FenceGeneration++ },
		func(value *jobRecord) { value.WorkerNonce += "other" },
		func(value *jobRecord) { value.Worker.PID++ },
		func(value *jobRecord) { value.Worker.BootID = "other" },
		func(value *jobRecord) { value.Worker.StartToken++ },
		func(value *jobRecord) { value.WorkerSocket += "other" },
	}
	for index, mutate := range mutations {
		changed := workerCloneRecord(record)
		mutate(changed)
		if workerRecoveryMAC(changed, "probe-request", challenge) == base {
			t.Fatalf("recovery binding mutation %d left proof unchanged", index)
		}
	}
	challenge[0]++
	if workerRecoveryMAC(record, "probe-request", challenge) == base {
		t.Fatal("recovery challenge did not bind fresh proof")
	}
	missingBirth := workerCloneRecord(record)
	missingBirth.Worker.StartToken = 0
	if validateWorkerRecovery(missingBirth) == nil {
		t.Fatal("PID-only worker continuity was accepted")
	}
	quarantined := workerCloneRecord(record)
	quarantined.StorageQuarantined = true
	if validateWorkerRecovery(quarantined) == nil {
		t.Fatal("quarantined durable storage was accepted as worker continuity")
	}
}

func workerTestRecord() *jobRecord {
	owner := &v1.PackageOwnerIdentity{
		OwnerId:    strings.Repeat("1", 64),
		StoreEpoch: strings.Repeat("2", 64),
		PolicyRevision: strings.Repeat(
			"3",
			64,
		),
		Authentication: v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID,
	}
	identity := homebrewexec.Identity{
		ProviderID: "homebrew:worker-test",
		Prefix:     "/owned/prefix",
		Profile:    "reviewed-test-profile",
		CodeDigest: strings.Repeat(
			"4",
			64,
		),
		ConfigDigest:     strings.Repeat("5", 64),
		CredentialsKnown: true,
		ControlsReviewed: true,
		Git:              homebrewexec.GitIdentity{TrustPolicy: homebrewexec.GitTrustStrict},
	}
	selection := homebrewexec.Selection{
		Identity:          identity,
		Name:              "example",
		FullName:          "owned/tap/example",
		Kind:              "formula",
		CurrentVersion:    "2.0_1",
		DefinitionDigest:  strings.Repeat("6", 64),
		InstalledVersions: []string{"1.0"},
	}
	config := homebrewexec.Config{
		Prefix:               identity.Prefix,
		ExpectedCodeDigest:   identity.CodeDigest,
		AllowQueries:         true,
		AllowFormulaUpgrades: true,
		GitTrustPolicy:       homebrewexec.GitTrustStrict,
	}
	execution := ownerExecutionIdentity(owner, &identity, &config)
	ref := &v1.PackageUpdateRef{
		ProviderInstanceId: identity.ProviderID,
		SnapshotId:         "snapshot",
		NativeKind:         v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA,
		CanonicalName:      selection.FullName,
	}
	receipt := &v1.PackageJobReceipt{
		Ref: &v1.PackageJobRef{
			OwnerId:    owner.GetOwnerId(),
			StoreEpoch: owner.GetStoreEpoch(),
			JobId:      strings.Repeat("7", 64),
		},
		IntentDigest: strings.Repeat(
			"8",
			64,
		),
		AttemptTokenDigest: strings.Repeat("9", 64),
		Identity:           execution,
		Selection:          ref,
		Sequence:           1,
		CreatedUnixNano:    1_800_000_000_000_000_000,
		Phase:              v1.PackageJobPhase_PACKAGE_JOB_PHASE_ADMITTED,
		Submission:         v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED,
		NativeResult: &v1.PackageNativeResult{
			Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_NOT_STARTED,
		},
		Verification: &v1.PackageTargetVerification{
			Status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_RUN,
		},
		AuthenticatedActor:    "native-uid:501",
		EffectEnvelopeQuality: v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY,
		ActiveBarrier:         true,
	}
	proposal := &v1.PackageUpgradeProposal{
		ProposalId:   "proposal",
		IntentDigest: receipt.GetIntentDigest(),
		Identity:     proto.Clone(execution).(*v1.PackageExecutionIdentity),
		Selection:    proto.Clone(ref).(*v1.PackageUpdateRef),
		ObservedInstalledVersions: slices.Clone(
			selection.InstalledVersions,
		),
		ObservedCurrentVersion: selection.CurrentVersion,
		DefinitionDigest:       selection.DefinitionDigest,
		EffectEnvelope:         nativeEffectEnvelope(&identity.Git),
	}
	return &jobRecord{
		Receipt:   receipt,
		Proposal:  proposal,
		Selection: selection,
		Config:    config,
		Worker:    workerIdentity{BootID: "01234567-89ab-cdef-0123-456789abcdef", PID: 42, StartToken: 12345},
		WorkerNonce: strings.Repeat(
			"a",
			64,
		),
		WorkerSocket:    "/private/w-0123456789abcdef01234567.sock",
		FenceGeneration: 7,
	}
}

func workerCloneRecord(record *jobRecord) *jobRecord {
	clone := *record
	clone.Receipt = proto.Clone(record.Receipt).(*v1.PackageJobReceipt)
	clone.Proposal = proto.Clone(record.Proposal).(*v1.PackageUpgradeProposal)
	clone.Selection.InstalledVersions = slices.Clone(record.Selection.InstalledVersions)
	return &clone
}
