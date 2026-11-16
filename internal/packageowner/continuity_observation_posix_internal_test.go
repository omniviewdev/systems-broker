//go:build darwin || linux

package packageowner

import (
	"os"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestStaleContinuityProbeCannotOverwriteOriginalWorkerProgress(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"claim-before-endpoint", "native-start-after-claim"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			assertStaleContinuityProbePreservesProgress(t, stage)
		})
	}
}

func assertStaleContinuityProbePreservesProgress(t *testing.T, stage string) {
	t.Helper()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "stale-continuity")
	record.FenceGeneration, record.Receipt.ActiveBarrier = 7, true
	if err := state.createJob(record); err != nil {
		t.Fatal(err)
	}
	observed, err := state.readJob(record.Receipt.GetRef().GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	identity, err := nativeWorkerIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := claimWorker(state, observed, identity)
	if err != nil {
		t.Fatal(err)
	}
	if stage == "native-start-after-claim" {
		observed = claimed
		if err = recordWorkerNativeStart(state, claimed, os.Getpid()); err != nil {
			t.Fatal(err)
		}
	}
	before, err := state.readJob(record.Receipt.GetRef().GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	listener := &service{store: state}
	returned, err := listener.markContinuityLost(observed, "failed older worker probe")
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(returned.Receipt, before.Receipt) || returned.Worker != before.Worker ||
		returned.Native != before.Native || returned.FenceGeneration != before.FenceGeneration {
		t.Fatal("stale continuity probe overwrote original worker progress or its prefix barrier")
	}
	latest, err := state.readJob(record.Receipt.GetRef().GetJobId())
	if err != nil || !proto.Equal(latest.Receipt, before.Receipt) {
		t.Fatal("stale probe persisted a new receipt despite newer worker evidence")
	}
}

func TestContinuityLossPreservesStartupDiagnosticAndUnknownBarrier(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "startup-diagnostic")
	record.FenceGeneration, record.Receipt.ActiveBarrier = 7, true
	if err := state.createJob(record); err != nil {
		t.Fatal(err)
	}
	observed, err := state.readJob(record.Receipt.GetRef().GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	listener := &service{store: state}
	diagnostic := workerStartupDiagnosticPrefix + "runtime prerequisite rejected; native submission remains possible"
	first, err := listener.markContinuityLost(observed, diagnostic)
	if err != nil {
		t.Fatal(err)
	}
	reason := "Authenticated worker continuity was lost; automatic replay is forbidden"
	next, err := listener.markContinuityLost(first, reason)
	if err != nil {
		t.Fatal(err)
	}
	if next.Receipt.GetRecoveryReason() != diagnostic || next.Receipt.GetAmbiguityReason() != reason ||
		next.Receipt.GetPhase() != v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE ||
		next.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED ||
		!next.Receipt.GetActiveBarrier() || !next.Receipt.GetContinuingEffectsUnknown() {
		t.Fatal("later lookup erased actionable startup evidence or weakened uncertain submission and its barrier")
	}
	again, err := listener.markContinuityLost(next, reason)
	if err != nil || !proto.Equal(again.Receipt, next.Receipt) {
		t.Fatal("unchanged continuity failure rewrote the durable receipt")
	}
}
