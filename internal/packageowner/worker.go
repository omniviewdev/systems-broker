package packageowner

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

const (
	workerBootstrapTimeout  = 5 * time.Second
	workerBootstrapFD       = 3
	workerFenceFD           = 4
	workerReadinessFD       = 5
	workerBootstrapMinBytes = 32
	workerBootstrapMaxBytes = 256
)

const (
	workerStartupProtocolVersion  = 1
	workerStartupStatusBytes      = 4
	workerStartupDiagnosticPrefix = "Typed worker startup diagnostic: "
)

type workerStartupStage byte

const (
	workerStartupReady workerStartupStage = iota
	workerStartupAvailability
	workerStartupRuntime
	workerStartupStore
	workerStartupRecord
	workerStartupQuarantine
	workerStartupBootstrap
	workerStartupBinding
	workerStartupAdmission
	workerStartupFence
	workerStartupIdentity
	workerStartupClaim
	workerStartupRecovery
)

type workerStartupCause byte

const (
	workerStartupNoFailure workerStartupCause = iota
	workerStartupValidation
	workerStartupCredentials
	workerStartupSession
	workerStartupNullInput
	workerStartupControllingTTY
	workerStartupBootstrapPipe
	workerStartupBootstrapDeadline
	workerStartupBootstrapData
	workerStartupBootIdentity
	workerStartupProcessIdentity
	workerStartupPermission
	workerStartupMissing
	workerStartupDeadline
	workerStartupClosed
)

func (cause workerStartupCause) description() string {
	switch cause {
	case workerStartupNoFailure:
		return "no startup failure"
	case workerStartupValidation:
		return "validation or native evidence was unavailable"
	case workerStartupCredentials:
		return "matching non-root native credentials were not established"
	case workerStartupSession:
		return "a detached native session and process group were not established"
	case workerStartupNullInput:
		return "standard input was not the native null device"
	case workerStartupControllingTTY:
		return "absence of a controlling terminal was not established"
	case workerStartupBootstrapPipe:
		return "the inherited private bootstrap pipe was unavailable"
	case workerStartupBootstrapDeadline:
		return "the private bootstrap read deadline was unavailable"
	case workerStartupBootstrapData:
		return "private bootstrap data was incomplete or exceeded its bound"
	case workerStartupBootIdentity:
		return "native boot identity was unavailable or malformed"
	case workerStartupProcessIdentity:
		return "native process birth or credential evidence was invalid"
	case workerStartupPermission:
		return "native access was denied"
	case workerStartupMissing:
		return "a required native object was absent"
	case workerStartupDeadline:
		return "a bounded startup operation reached its deadline"
	case workerStartupClosed:
		return "a required native descriptor was closed"
	default:
		return "invalid worker startup failure code"
	}
}

type workerStartupCauseError struct {
	cause workerStartupCause
}

func (failure workerStartupCauseError) Error() string {
	return failure.cause.description()
}

// Startup status is a closed four-byte private protocol, never raw stderr.
// Even a valid failure report cannot prove non-submission or release a barrier.
type workerStartupStatus struct {
	stage workerStartupStage
	cause workerStartupCause
}

func (status workerStartupStatus) valid() bool {
	if status.stage == workerStartupReady {
		return status.cause == workerStartupNoFailure
	}
	return status.stage <= workerStartupRecovery &&
		status.cause >= workerStartupValidation && status.cause <= workerStartupClosed
}

func (status workerStartupStatus) bytes() [workerStartupStatusBytes]byte {
	return [workerStartupStatusBytes]byte{'W', workerStartupProtocolVersion, byte(status.stage), byte(status.cause)}
}

func (stage workerStartupStage) description() string {
	switch stage {
	case workerStartupReady:
		return "native worker readiness"
	case workerStartupAvailability:
		return "native worker availability"
	case workerStartupRuntime:
		return "detached runtime validation"
	case workerStartupStore:
		return "authenticated store open"
	case workerStartupRecord:
		return "authenticated admission read"
	case workerStartupQuarantine:
		return "storage quarantine validation"
	case workerStartupBootstrap:
		return "private bootstrap read"
	case workerStartupBinding:
		return "private bootstrap binding"
	case workerStartupAdmission:
		return "sealed admission validation"
	case workerStartupFence:
		return "inherited prefix fence adoption"
	case workerStartupIdentity:
		return "native worker birth identity"
	case workerStartupClaim:
		return "durable worker claim"
	case workerStartupRecovery:
		return "private authenticated recovery setup"
	default:
		return "invalid startup stage"
	}
}

type workerStartupError struct {
	status workerStartupStatus
}

func (failure workerStartupError) Error() string {
	return workerStartupDiagnosticPrefix + failure.status.stage.description() + ": " + failure.status.cause.description() +
		"; native submission remains possible and the durable prefix barrier is unchanged"
}

func workerStartupFailureStatus(stage workerStartupStage, err error) workerStartupStatus {
	cause := workerStartupValidation
	var failure workerStartupCauseError
	switch {
	case errors.As(err, &failure):
		cause = failure.cause
	case errors.Is(err, os.ErrPermission):
		cause = workerStartupPermission
	case errors.Is(err, os.ErrNotExist):
		cause = workerStartupMissing
	case errors.Is(err, os.ErrDeadlineExceeded):
		cause = workerStartupDeadline
	case errors.Is(err, os.ErrClosed):
		cause = workerStartupClosed
	}
	return workerStartupStatus{stage: stage, cause: cause}
}

func workerStartupDiagnostic(err error) string {
	var failure workerStartupError
	if errors.As(err, &failure) && failure.status.valid() && failure.status.stage != workerStartupReady {
		return failure.Error()
	}
	return ""
}

// runWorker owns exactly one admitted native operation. Its lifetime has no
// listener, Broker or client context, and no path signals the native writer.
func runWorker(stateDir, jobID string) (resultErr error) {
	stage := workerStartupAvailability
	defer func() {
		if resultErr != nil && stage != workerStartupReady {
			_ = notifyWorkerStartup(workerStartupFailureStatus(stage, resultErr))
		}
	}()
	if err := workerNativeAvailable(); err != nil {
		return err
	}
	stage = workerStartupRuntime
	if err := validateWorkerRuntime(); err != nil {
		return err
	}
	stage = workerStartupStore
	state, err := openStore(stateDir, false)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, state.Close()) }()
	record, stage, err := readWorkerAdmission(state, jobID)
	if err != nil {
		return err
	}
	stage = workerStartupFence
	fence, err := adoptPrefixFence(record, workerFenceFD)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, fence.Close()) }()
	stage = workerStartupIdentity
	identity, err := nativeWorkerIdentity(os.Getpid())
	if err != nil {
		return err
	}
	stage = workerStartupClaim
	record, err = claimWorker(state, record, identity)
	if err != nil {
		return err
	}
	stage = workerStartupRecovery
	recovery, err := startWorkerRecovery(record)
	if err != nil {
		return errors.Join(
			err,
			settleWorkerUnstarted(
				state,
				record,
				"Private worker recovery could not be established; native upgrade was not submitted",
			),
		)
	}
	defer func() { resultErr = errors.Join(resultErr, recovery.Close()) }()
	// A lost startup observer does not revoke durable admission or cancel work.
	stage = workerStartupReady
	_ = notifyWorkerStartup(workerStartupStatus{})

	return runWorkerOperation(state, record)
}

func readWorkerAdmission(state *store, jobID string) (*jobRecord, workerStartupStage, error) {
	record, err := state.readJob(jobID)
	if err != nil {
		return nil, workerStartupRecord, err
	}
	if record.StorageQuarantined {
		return nil, workerStartupQuarantine,
			errors.New("worker storage is quarantined; native execution or replay is forbidden")
	}
	bootstrap, err := readWorkerBootstrap()
	if err != nil {
		return nil, workerStartupBootstrap, err
	}
	defer clear(bootstrap)
	if subtle.ConstantTimeCompare(bootstrap, []byte(record.WorkerNonce)) != 1 {
		return nil, workerStartupBinding, errors.New("worker bootstrap does not match the admitted operation")
	}
	if err = validateWorkerAdmission(state, record, jobID); err != nil {
		return nil, workerStartupAdmission, err
	}
	return record, workerStartupAdmission, nil
}

func runWorkerOperation(state *store, record *jobRecord) error {
	work, cancel := context.WithTimeout(context.Background(), ownerQueryTimeout)
	config := record.Config
	engine, err := homebrewexec.Open(work, &config)
	if err == nil {
		var current homebrewexec.Identity
		current, err = engine.Revalidate(work)
		if err == nil && current != record.Selection.Identity {
			err = errors.New("worker native identity differs from the sealed proposal")
		}
	}
	cancel()
	if err != nil {
		return errors.Join(
			err,
			settleWorkerUnstarted(
				state,
				record,
				"Enrolled native identity or policy changed before submission; native upgrade was not submitted",
			),
		)
	}
	_, err = mutateWorkerJob(state, record, func(current *jobRecord) {
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_APPLYING
		current.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED
		current.Receipt.NativeResult = &v1.PackageNativeResult{
			Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE,
		}
		current.Receipt.Cancellation = v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_TOO_LATE
		current.Receipt.ContinuingEffectsUnknown = true
		current.Receipt.AmbiguityReason = "Native submission intent is durable; actual start or completion may not yet be recorded"
	})
	if err != nil {
		// Upgrade is never called if the before-fork journal did not fsync.
		return errors.Join(
			err,
			settleWorkerUnstarted(
				state,
				record,
				"Native submission intent could not be durably recorded; native upgrade was not submitted",
			),
		)
	}

	diagnostics := &workerDiagnostics{}
	stdout, stderr := diagnostics.writers()
	native, nativeErr := engine.Upgrade(&record.Selection, homebrewexec.Output{
		Stdout: stdout, Stderr: stderr,
		OnStarted: func(pid int) error { return recordWorkerNativeStart(state, record, pid) },
	})
	// Upgrade is called once only. Its adapter owns wait and independent capped
	// output drainage even when the start journal, listener or sink fails.
	output := diagnostics.finish(native)
	_, observedErr := mutateWorkerJob(state, record, func(current *jobRecord) {
		applyWorkerNativeResult(current, native, output)
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_VERIFYING
	})

	verification := workerVerificationBase(&record.Selection)
	work, cancel = context.WithTimeout(context.Background(), ownerQueryTimeout)
	snapshot, queryErr := engine.Query(work)
	cancel()
	if queryErr != nil {
		verification.Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNAVAILABLE
		verification.Reason = "Fresh native requested-target observation failed; native completion remains a separate fact"
	} else {
		verification = verifyWorkerTarget(&record.Selection, snapshot)
	}
	settled, settleErr := mutateWorkerJob(state, record, func(current *jobRecord) {
		applyWorkerNativeResult(current, native, output)
		current.Receipt.Verification = verification
		ended := time.Now().UnixNano()
		current.Receipt.EndedUnixNano = &ended
		if current.NativeWaitComplete && current.NativeDrainComplete {
			current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
		} else {
			current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE
		}
	})
	if settleErr == nil && settled.NativeWaitComplete && settled.NativeDrainComplete {
		// Settlement is fsynced before the durable barrier can be cleared. The
		// store clears ActiveBarrier itself, under its cross-process sequence lock.
		settleErr = state.clearPrefix(settled)
	}
	return errors.Join(nativeErr, observedErr, queryErr, settleErr)
}

func readWorkerBootstrap() ([]byte, error) {
	if err := prepareWorkerBootstrap(); err != nil {
		return nil, err
	}
	file := os.NewFile(workerBootstrapFD, "package-owner-bootstrap")
	if file == nil {
		return nil, workerStartupCauseError{cause: workerStartupBootstrapPipe}
	}
	defer file.Close()
	if err := file.SetReadDeadline(time.Now().Add(workerBootstrapTimeout)); err != nil {
		return nil, workerStartupCauseError{cause: workerStartupBootstrapDeadline}
	}
	data, err := io.ReadAll(io.LimitReader(file, workerBootstrapMaxBytes+1))
	if err != nil || len(data) < workerBootstrapMinBytes || len(data) > workerBootstrapMaxBytes {
		clear(data)
		return nil, workerStartupCauseError{cause: workerStartupBootstrapData}
	}
	return data, nil
}

func validateWorkerAdmission(state *store, record *jobRecord, jobID string) error {
	if record != nil && record.StorageQuarantined {
		return errors.New("worker storage is quarantined; native execution or replay is forbidden")
	}
	if err := state.validateJob(record); err != nil {
		return err
	}
	uid, err := currentNativeUID()
	if err != nil {
		return err
	}
	actor := "native-uid:" + strconv.FormatUint(uint64(uid), 10)
	if err = validateWorkerNativeAdmission(record, jobID, actor, uid); err != nil {
		return err
	}
	if err = validateWorkerProposal(record); err != nil {
		return err
	}
	digest, err := validateWorkerIntent(record)
	if err != nil {
		return err
	}
	// Expiry after durable admission does not authorize replay or revoke this
	// one operation. Verify the store-issued binding at its recorded admission.
	if err = state.verifyAttempt(
		record.Proposal.GetAttemptToken(), digest, actor, record.Selection.Identity.ProviderID,
		time.Unix(0, record.Receipt.GetCreatedUnixNano()),
	); err != nil {
		return err
	}
	return validateWorkerSocket(record.WorkerSocket)
}

func validateWorkerNativeAdmission(record *jobRecord, jobID, actor string, uid uint32) error {
	selection, receipt, proposal := &record.Selection, record.Receipt, record.Proposal
	policy, err := homebrewexec.NormalizeGitTrustPolicy(record.Config.GitTrustPolicy)
	if err != nil || policy != record.Config.GitTrustPolicy || selection.Identity.Git.TrustPolicy != policy {
		return errors.New("worker admission Git trust policy differs from immutable enrolled authority")
	}
	if receipt.GetRef().GetJobId() != jobID || !receipt.GetActiveBarrier() || record.FenceGeneration == 0 ||
		selection.Kind != ownerNativeFormulaKind || selection.Name == "" ||
		selection.FullName == "" || selection.CurrentVersion == "" ||
		!validOwnerDigest(selection.DefinitionDigest) || len(selection.InstalledVersions) == 0 ||
		!record.Config.AllowQueries || !record.Config.AllowFormulaUpgrades ||
		!selection.Identity.ControlsReviewed || !selection.Identity.CredentialsKnown ||
		selection.Identity.UID != uid || int64(selection.Identity.GID) != int64(os.Getgid()) ||
		receipt.GetAuthenticatedActor() != actor || proposal.GetAuthenticatedActor() != actor {
		return errors.New("worker admission lacks exact native actor, formula, policy or prefix fence binding")
	}
	return nil
}

func validateWorkerProposal(record *jobRecord) error {
	selection, receipt, proposal := &record.Selection, record.Receipt, record.Proposal
	if !proto.Equal(receipt.GetIdentity(), proposal.GetIdentity()) ||
		!proto.Equal(receipt.GetSelection(), proposal.GetSelection()) {
		return errors.New("worker sealed proposal, receipt and native selection differ")
	}
	owner := proposal.GetIdentity().GetOwner()
	expected := ownerExecutionIdentity(owner, &selection.Identity, &record.Config)
	sameUID := v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID
	formula := v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA
	ref := proposal.GetSelection()
	if !proto.Equal(proposal.GetIdentity(), expected) || !validOwnerDigest(owner.GetPolicyRevision()) ||
		owner.GetAuthentication() != sameUID || ref.GetProviderInstanceId() != selection.Identity.ProviderID ||
		ref.GetNativeKind() != formula || ref.GetCanonicalName() != selection.FullName || ref.GetSnapshotId() == "" ||
		!slices.Equal(proposal.GetObservedInstalledVersions(), selection.InstalledVersions) ||
		proposal.GetObservedCurrentVersion() != selection.CurrentVersion ||
		proposal.GetDefinitionDigest() != selection.DefinitionDigest {
		return errors.New("worker sealed proposal, receipt and native selection differ")
	}
	return nil
}

func validateWorkerIntent(record *jobRecord) (string, error) {
	receipt, proposal := record.Receipt, record.Proposal
	digest, err := proposalIntentDigest(proposal)
	quality := v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY
	if err != nil || digest != receipt.GetIntentDigest() ||
		proposal.GetRequiredConfirmationPhrase() != "UPGRADE "+record.Selection.FullName+" "+digest ||
		!proto.Equal(proposal.GetEffectEnvelope(), nativeEffectEnvelope(&record.Selection.Identity.Git)) ||
		receipt.GetEffectEnvelopeQuality() != quality || receipt.GetCreatedUnixNano() <= 0 ||
		proposal.GetCreatedUnixNano() > receipt.GetCreatedUnixNano() ||
		receipt.GetCreatedUnixNano() >= proposal.GetExpiresUnixNano() {
		return "", errors.New("worker canonical intent, approval disclosure or admission time is invalid")
	}
	return digest, nil
}

func claimWorker(state *store, record *jobRecord, identity workerIdentity) (*jobRecord, error) {
	return state.updateJob(record.Receipt.GetRef().GetJobId(), func(current *jobRecord) error {
		if !sameWorkerBinding(current, record) || current.Worker != (workerIdentity{}) ||
			current.Native != (workerIdentity{}) ||
			current.NativeWaitComplete ||
			current.NativeDrainComplete ||
			current.Receipt.GetNativeResult().GetStarted() ||
			!current.Receipt.GetActiveBarrier() ||
			current.Receipt.GetPhase() == v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED {
			return errors.New(
				"worker admission was already claimed or its sealed operation changed; replay is forbidden",
			)
		}
		current.Worker = identity
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_PREPARING
		current.Receipt.RecoveryReason = "Detached typed worker established native process birth identity and is preparing private recovery"
		return nil
	})
}

func mutateWorkerJob(state *store, admitted *jobRecord, mutate func(*jobRecord)) (*jobRecord, error) {
	return state.updateJob(admitted.Receipt.GetRef().GetJobId(), func(current *jobRecord) error {
		if !sameWorkerBinding(current, admitted) || current.Worker != admitted.Worker ||
			!current.Receipt.GetActiveBarrier() {
			return errors.New("worker sealed operation, process identity or prefix barrier changed")
		}
		mutate(current)
		return nil
	})
}

func sameWorkerBinding(current, admitted *jobRecord) bool {
	if current == nil || admitted == nil || current.StorageQuarantined || admitted.StorageQuarantined ||
		current.Receipt == nil || admitted.Receipt == nil {
		return false
	}
	left, right := current.Receipt, admitted.Receipt
	return current.Config == admitted.Config && current.Selection.Identity == admitted.Selection.Identity &&
		current.Selection.Name == admitted.Selection.Name && current.Selection.FullName == admitted.Selection.FullName &&
		current.Selection.Kind == admitted.Selection.Kind && current.Selection.CurrentVersion == admitted.Selection.CurrentVersion &&
		current.Selection.DefinitionDigest == admitted.Selection.DefinitionDigest &&
		slices.Equal(current.Selection.InstalledVersions, admitted.Selection.InstalledVersions) &&
		current.WorkerNonce == admitted.WorkerNonce && current.WorkerSocket == admitted.WorkerSocket &&
		current.FenceGeneration == admitted.FenceGeneration && proto.Equal(current.Proposal, admitted.Proposal) &&
		proto.Equal(left.GetRef(), right.GetRef()) && proto.Equal(left.GetIdentity(), right.GetIdentity()) &&
		proto.Equal(left.GetSelection(), right.GetSelection()) && left.GetIntentDigest() == right.GetIntentDigest() &&
		left.GetAttemptTokenDigest() == right.GetAttemptTokenDigest() && left.GetAuthenticatedActor() == right.GetAuthenticatedActor() &&
		left.GetCreatedUnixNano() == right.GetCreatedUnixNano() &&
		left.GetAttemptTokenExpiresUnixNano() == right.GetAttemptTokenExpiresUnixNano() &&
		left.GetEffectEnvelopeQuality() == right.GetEffectEnvelopeQuality()
}

func recordWorkerNativeStart(state *store, record *jobRecord, pid int) error {
	identity, identityErr := nativeWorkerIdentity(pid)
	_, journalErr := mutateWorkerJob(state, record, func(current *jobRecord) {
		current.Native = identity
		started := time.Now().UnixNano()
		current.Receipt.StartedUnixNano = &started
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_APPLYING
		current.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED
		current.Receipt.NativeResult = &v1.PackageNativeResult{
			Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_RUNNING,
			Started: true,
		}
		current.Receipt.ContinuingEffectsUnknown = true
		current.Receipt.AmbiguityReason = ""
		if identityErr != nil {
			current.Receipt.RecoveryReason = "Native start was observed, but native process creation evidence could not be collected"
		} else {
			current.Receipt.RecoveryReason = "Native start and native process creation evidence were durably recorded"
		}
	})
	return errors.Join(identityErr, journalErr)
}

func applyWorkerNativeResult(record *jobRecord, result homebrewexec.ExecutionResult, output *v1.PackageJobOutput) {
	receipt := record.Receipt
	native := &v1.PackageNativeResult{Started: result.Started, Exited: result.Exited}
	switch {
	case !result.Started:
		native.Outcome = v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_NOT_STARTED
		receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED
	case !result.Exited:
		native.Outcome = v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE
		receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED
	case result.ExitCode == 0 && result.Signal == "":
		native.Outcome = v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED
		receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED
	default:
		native.Outcome = v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_FAILED
		receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED
	}
	if result.Exited && result.ExitCode >= 0 && result.ExitCode <= math.MaxInt32 {
		native.ExitCode = new(int32(result.ExitCode))
	}
	if result.Signal != "" {
		native.Signal = new(result.Signal)
	}
	receipt.NativeResult, receipt.Output = native, output
	record.NativeWaitComplete = !result.Started || result.Exited
	record.NativeDrainComplete = !result.Started || result.StreamsDrained
	receipt.ContinuingEffectsUnknown = result.Started
	receipt.Cancellation = v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_TOO_LATE
	if record.NativeWaitComplete && record.NativeDrainComplete {
		receipt.AmbiguityReason = ""
		receipt.RecoveryReason = "Native command wait and output drainage are known; requested-target verification and continuing script effects remain separate"
	} else {
		receipt.AmbiguityReason = "Native command lifetime or complete native pipe drainage could not be established; durable prefix barrier remains"
		receipt.RecoveryReason = "No replay or automatic repair is authorized"
	}
}

func settleWorkerUnstarted(state *store, record *jobRecord, reason string) error {
	settled, err := mutateWorkerJob(state, record, func(current *jobRecord) {
		applyWorkerNativeResult(
			current,
			homebrewexec.ExecutionResult{ExitCode: -1, OutputComplete: true},
			&v1.PackageJobOutput{Complete: true},
		)
		ended := time.Now().UnixNano()
		current.Receipt.EndedUnixNano = &ended
		current.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
		current.Receipt.Verification = workerVerificationBase(&current.Selection)
		current.Receipt.Verification.Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_RUN
		current.Receipt.Verification.Reason = "Native upgrade was not submitted; no post-upgrade verification ran"
		current.Receipt.RecoveryReason = reason
	})
	if err != nil {
		return err
	}
	return state.clearPrefix(settled)
}

func workerVerificationBase(selection *homebrewexec.Selection) *v1.PackageTargetVerification {
	return &v1.PackageTargetVerification{
		BeforeInstalledVersions: slices.Clone(
			selection.InstalledVersions,
		),
		ExpectedCurrentVersion: selection.CurrentVersion,
	}
}

func verifyWorkerTarget(
	selection *homebrewexec.Selection,
	snapshot *homebrewexec.Snapshot,
) *v1.PackageTargetVerification {
	verification := workerVerificationBase(selection)
	verification.Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_UNAVAILABLE
	if snapshot == nil || snapshot.Identity != selection.Identity || snapshot.Start.IsZero() ||
		snapshot.End.Before(snapshot.Start) {
		verification.Reason = "Fresh native observation did not preserve the admitted execution identity or collection interval"
		return verification
	}
	verification.CollectionStartUnixNano = snapshot.Start.UnixNano()
	verification.CollectionEndUnixNano = snapshot.End.UnixNano()
	var target *homebrewexec.Entry
	for index := range snapshot.Entries {
		entry := &snapshot.Entries[index]
		if entry.Kind != selection.Kind || entry.FullName != selection.FullName {
			continue
		}
		if entry.Name != selection.Name || target != nil {
			verification.Reason = "Fresh native requested-target identity was ambiguous"
			return verification
		}
		target = entry
	}
	verification.Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED
	if target == nil {
		verification.Reason = "Exact requested native formula was absent from the fresh installed observation"
		return verification
	}
	verification.AfterInstalledVersions = slices.Clone(target.InstalledVersions)
	if selection.CurrentVersion != "" && slices.Contains(target.InstalledVersions, selection.CurrentVersion) {
		verification.Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_VERIFIED
		verification.Reason = "Exact requested native candidate appears among installed versions; this does not prove application health or cessation of script effects"
	} else {
		verification.Reason = "Fresh installed versions do not contain the exact requested native candidate; no version ordering was inferred"
	}
	return verification
}
