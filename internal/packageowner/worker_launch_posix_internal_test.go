//go:build darwin || linux

package packageowner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func TestMain(tests *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "package-owner" {
		if err := Run(context.Background(), os.Args[2:], os.Stdout, os.Stderr); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(tests.Run())
}

func TestControllerTypedWorkerLaunchUsesOnlyPrivateDescriptors(t *testing.T) {
	t.Parallel()
	bootstrapRead, bootstrapWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrapRead.Close()
	defer bootstrapWrite.Close()
	fenceRead, fenceWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer fenceRead.Close()
	defer fenceWrite.Close()
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyRead.Close()
	defer readyWrite.Close()
	command := typedWorkerCommand(
		"/explicit/current/broker",
		"/private/owner/state",
		"opaquejob",
		bootstrapRead,
		fenceRead,
		readyWrite,
	)
	want := []string{
		"/explicit/current/broker",
		"package-owner",
		"worker",
		"--state-dir",
		"/private/owner/state",
		"--job",
		"opaquejob",
	}
	if !slices.Equal(command.Args, want) {
		t.Fatalf("worker argv = %q", command.Args)
	}
	if len(command.ExtraFiles) != 3 || command.ExtraFiles[0] != bootstrapRead || command.ExtraFiles[1] != fenceRead ||
		command.ExtraFiles[2] != readyWrite {
		t.Fatal("worker did not inherit exactly FD3 bootstrap, FD4 fence, FD5 readiness")
	}
	if command.SysProcAttr == nil || !command.SysProcAttr.Setsid || command.SysProcAttr.Setctty ||
		command.Stdin != nil || command.Stdout != nil || command.Stderr != nil {
		t.Fatal("worker remains attached to a TTY, listener output, or input")
	}
	if !slices.Equal(command.Env, []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C", "LC_ALL=C"}) {
		t.Fatalf("worker inherited ambient environment: %q", command.Env)
	}
	for _, value := range append(slices.Clone(command.Args), command.Env...) {
		if strings.Contains(value, "nonce") || strings.Contains(value, "upgrade") ||
			strings.Contains(value, "HOMEBREW") {
			t.Fatal("worker argv/environment exposed native command material or a bootstrap secret")
		}
	}
}

func TestWorkerStartupStatusIsBoundedAndClosed(t *testing.T) {
	t.Parallel()
	ready := workerStartupStatus{}.bytes()
	if err := readWorkerStartup(bytes.NewReader(ready[:])); err != nil {
		t.Fatal(err)
	}
	for stage := workerStartupAvailability; stage <= workerStartupRecovery; stage++ {
		status := workerStartupStatus{stage: stage, cause: workerStartupValidation}
		failure := workerStartupError{status: status}
		message := status.bytes()
		err := readWorkerStartup(bytes.NewReader(message[:]))
		if diagnostic := workerStartupDiagnostic(err); diagnostic != failure.Error() ||
			len(diagnostic) > 384 || !strings.HasPrefix(diagnostic, workerStartupDiagnosticPrefix) {
			t.Fatalf("startup diagnostic = %q, error = %v", diagnostic, err)
		}
	}
	for _, malformed := range [][]byte{
		nil,
		{'1'},
		{'W', workerStartupProtocolVersion, byte(workerStartupRuntime)},
		{'W', workerStartupProtocolVersion + 1, 0, 0},
		{'W', workerStartupProtocolVersion, 0, byte(workerStartupValidation)},
		{'W', workerStartupProtocolVersion, byte(workerStartupRuntime), 0},
		{'W', workerStartupProtocolVersion, 255, byte(workerStartupValidation)},
		{'W', workerStartupProtocolVersion, byte(workerStartupRuntime), 255},
		[]byte("untrusted stderr: nonce token environment"),
	} {
		reader := bytes.NewReader(malformed)
		err := readWorkerStartup(reader)
		controllerRequireCode(t, err, v1.Code_DATA_GAP)
		if workerStartupDiagnostic(err) != "" || len(malformed)-reader.Len() > workerStartupStatusBytes {
			t.Fatal("invalid startup bytes became a diagnostic or exceeded the fixed read bound")
		}
	}
}

func TestWorkerStartupCauseErrorsPreserveProtocolClassification(t *testing.T) {
	t.Parallel()
	for cause := workerStartupValidation; cause <= workerStartupClosed; cause++ {
		nativeErr := errors.Join(os.ErrPermission, workerStartupCauseError{cause: cause})
		status := workerStartupFailureStatus(workerStartupRuntime, nativeErr)
		if status.stage != workerStartupRuntime || status.cause != cause {
			t.Fatalf("typed cause %d became startup status %+v", cause, status)
		}
		message := status.bytes()
		failure, ok := errors.AsType[workerStartupError](readWorkerStartup(bytes.NewReader(message[:])))
		if !ok || failure.status != status {
			t.Fatalf("typed startup status did not survive its private protocol: %+v", status)
		}
	}
}

func TestWorkerDetachedNullInputReachesDurableConsumerReceipt(t *testing.T) {
	t.Parallel()
	state, record, fence := workerStartupTestAdmission(t)
	if _, err := homebrewexec.Inspect(t.Context(), &record.Config); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no-executable fixture did not reach native object lookup: %v", err)
	}
	service := controllerServiceForStore(state, record.Receipt.GetAuthenticatedActor())
	started, launchErr := service.launchWorker(record, fence)
	if !started || launchErr != nil {
		t.Fatalf("real detached worker startup = %t, %v", started, launchErr)
	}
	if err := fence.Close(); err != nil {
		t.Fatal(err)
	}
	ack, err := service.startedWorkerReceipt(record.Receipt.GetRef().GetJobId(), launchErr)
	if err != nil {
		t.Fatal(err)
	}
	if ack.GetPhase() == v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE {
		t.Fatalf("native null input prevented real worker startup: %v", ack)
	}
	receipt := workerStartupTestWaitReceipt(t, service, record.Receipt.GetRef())
	if receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED ||
		receipt.GetNativeResult().GetStarted() || receipt.GetActiveBarrier() ||
		!receipt.GetOutput().GetComplete() {
		t.Fatalf("real no-executable fixture lost durable non-submission evidence: %v", receipt)
	}
	latest, err := state.readJob(receipt.GetRef().GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if latest.Worker.PID <= 0 || latest.Worker.StartToken == 0 || !validWorkerBootID(latest.Worker.BootID) ||
		latest.Native != (workerIdentity{}) || !latest.NativeWaitComplete || !latest.NativeDrainComplete {
		t.Fatal(
			"consumer receipt did not come from a real claimed native worker with durable non-submission settlement",
		)
	}
}

func TestWorkerStartupFailureRetainsConsumerDiagnosticAndUnknownBarrier(t *testing.T) {
	t.Parallel()
	state, record, fence := workerStartupTestAdmission(t)
	bootstrapRead, bootstrapWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrapRead.Close()
	if _, err = bootstrapWrite.WriteString(record.WorkerNonce); err != nil {
		_ = bootstrapWrite.Close()
		t.Fatal(err)
	}
	if err = bootstrapWrite.Close(); err != nil {
		t.Fatal(err)
	}
	startupRead, startupWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer startupRead.Close()
	defer startupWrite.Close()
	if err = startupRead.SetReadDeadline(time.Now().Add(workerReadinessTimeout)); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := typedWorkerCommand(executable, state.rootPath(), record.Receipt.GetRef().GetJobId(),
		bootstrapRead, fence.file(), startupWrite)
	input, err := os.CreateTemp(filepath.Dir(state.rootPath()), "not-null-input-")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	command.Stdin = input
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	_ = bootstrapRead.Close()
	_ = startupWrite.Close()
	launchErr := readWorkerStartup(startupRead)
	if err = command.Wait(); err == nil {
		t.Fatal("real worker accepted non-null standard input")
	}
	want := workerStartupError{status: workerStartupStatus{stage: workerStartupRuntime, cause: workerStartupNullInput}}
	if diagnostic := workerStartupDiagnostic(launchErr); diagnostic != want.Error() {
		t.Fatalf("real worker startup diagnostic = %q; want %q", diagnostic, want.Error())
	}
	service := controllerServiceForStore(state, record.Receipt.GetAuthenticatedActor())
	ack, err := service.startedWorkerReceipt(record.Receipt.GetRef().GetJobId(), launchErr)
	if err != nil {
		t.Fatal(err)
	}
	if ack.GetRecoveryReason() != want.Error() {
		t.Fatalf("consumer admission lost actual startup failure: %v", ack)
	}
	request := &v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Ref{Ref: ack.GetRef()}}
	first, err := service.getJob(request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.getJob(request)
	if err != nil {
		t.Fatal(err)
	}
	if first.GetSequence() != second.GetSequence() ||
		second.GetPhase() != v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE ||
		second.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED ||
		second.GetNativeResult().GetStarted() || !second.GetContinuingEffectsUnknown() ||
		!second.GetActiveBarrier() || second.GetRecoveryReason() != want.Error() {
		t.Fatalf("later consumer lookup erased diagnostic or weakened unknown state: %v", second)
	}
	latest, err := state.readJob(ack.GetRef().GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if latest.Worker != (workerIdentity{}) || latest.NativeWaitComplete || latest.NativeDrainComplete {
		t.Fatal("startup failure bytes manufactured worker identity or native settlement proof")
	}
}

func workerStartupTestAdmission(t *testing.T) (*store, *jobRecord, *prefixFence) {
	t.Helper()
	state := workerStartupTestStore(t)
	record := workerStartupTestRecord(t, state)
	if err := state.enrollPrefix(&record.Selection.Identity); err != nil {
		t.Fatal(err)
	}
	if err := state.createJob(record); err != nil {
		t.Fatal(err)
	}
	jobID := record.Receipt.GetRef().GetJobId()
	fence, err := state.claimPrefix(&record.Selection.Identity, jobID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fence.Close() })
	record, err = state.readJob(jobID)
	if err != nil {
		t.Fatal(err)
	}
	if err = validateWorkerAdmission(state, record, jobID); err != nil {
		t.Fatalf("invalid sealed worker fixture: %v", err)
	}
	return state, record, fence
}

func workerStartupTestStore(t *testing.T) *store {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("real native worker startup supports only Darwin")
	}
	if _, err := currentNativeUID(); err != nil {
		t.Skip("real native worker startup requires matching non-root native credentials")
	}
	// Keep the private recovery path within Darwin's native Unix socket bound
	// without mutating process-wide temporary-directory environment variables.
	parent, err := makeSocketFixtureRoot()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if removeErr := os.RemoveAll(parent); removeErr != nil {
			t.Error(removeErr)
		}
	})
	state, err := openStore(filepath.Join(parent, "state"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	return state
}

func workerStartupTestRecord(t *testing.T, state *store) *jobRecord {
	t.Helper()
	record := controllerStoredRecord(t, state, "startup")
	prefix := storeTestIdentity(t, state, "no-native-executable")
	record.Selection.Identity.Prefix = prefix.Prefix
	record.Selection.Identity.PrefixObject = prefix.PrefixObject
	record.Selection.Identity.Git.TrustPolicy = homebrewexec.GitTrustDarwinAdmin
	record.Config.Prefix = prefix.Prefix
	record.Config.GitTrustPolicy = homebrewexec.GitTrustDarwinAdmin
	parent := filepath.Dir(state.rootPath())
	record.Config.Home = filepath.Join(parent, "home")
	record.Config.Cache = filepath.Join(parent, "cache")
	record.Config.Logs = filepath.Join(parent, "logs")
	record.Config.Temporary = filepath.Join(parent, "temporary")
	// All native directories exist, but no Homebrew or helper executable does.
	for _, directory := range []string{
		record.Config.Home, record.Config.Cache, record.Config.Logs, record.Config.Temporary,
		filepath.Join(record.Config.Prefix, "bin"),
	} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	record.Selection.Identity.Repository = prefix.Prefix
	record.Selection.Identity.Executable = filepath.Join(prefix.Prefix, "bin", "brew")
	record.Selection.Identity.UserConfigHome = filepath.Join(record.Config.Home, ".homebrew")
	record.Proposal.Identity.Owner.PolicyRevision = strings.Repeat("c", 64)
	record.Proposal.Identity = ownerExecutionIdentity(record.Proposal.GetIdentity().GetOwner(),
		&record.Selection.Identity, &record.Config)
	record.Receipt.Identity = proto.CloneOf(record.Proposal.GetIdentity())
	record.Proposal.EffectEnvelope = nativeEffectEnvelope(&record.Selection.Identity.Git)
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
	return record
}

func workerStartupTestWaitReceipt(
	t *testing.T,
	owner *service,
	ref *v1.PackageJobRef,
) *v1.PackageJobReceipt {
	t.Helper()
	request := &v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Ref{Ref: ref}}
	deadline := time.NewTimer(workerReadinessTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		receipt, err := owner.getJob(request)
		if err != nil {
			t.Fatal(err)
		}
		if receipt.GetPhase() == v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED {
			return receipt
		}
		select {
		case <-deadline.C:
			t.Fatalf("real detached worker did not finish the no-executable fixture: %v", receipt)
		case <-ticker.C:
		}
	}
}
