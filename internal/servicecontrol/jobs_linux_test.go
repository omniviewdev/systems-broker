//go:build linux

package servicecontrol_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/servicecontrol"
)

const testJobPrefix = "/org/freedesktop/systemd1/job/"

// These tests cover only private correlation logic, not native systemd behavior.
func TestQueuedJobResultCorrelatesExactManagerUnitAndJob(t *testing.T) {
	t.Parallel()
	observer := servicecontrol.NewJobObserverForTest("alpha.service", ":1.2")
	observer.Deliver(":1.99", testJobPrefix+"4", 4, "alpha.service", "failed")
	observer.Deliver(":1.2", testJobPrefix+"4", 4, "beta.service", "failed")
	observer.Deliver(":1.2", testJobPrefix+"3", 3, "alpha.service", "failed")
	observer.Deliver(":1.2", testJobPrefix+"4", 4, "alpha.service", "done")
	// Completion can arrive before the submission reply, then cancellation.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	outcome, nativeResult, limitation := observer.Wait(ctx, nil, testJobPrefix+"4")
	if outcome != v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_SUCCEEDED || nativeResult != "done" ||
		limitation != "" {
		t.Fatalf("outcome=%s native=%q limitation=%q", outcome, nativeResult, limitation)
	}
}

func TestOnlyNativeDoneReportsSuccess(t *testing.T) {
	t.Parallel()
	cases := []struct {
		label   string
		outcome v1.ServiceControlOutcome
	}{
		{"done", v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_SUCCEEDED},
		{"canceled", v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_CANCELED},
		{"timeout", v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_TIMED_OUT},
		{"failed", v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED},
		{"dependency", v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED},
		{"skipped", v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED},
		{"future-native-result", v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED},
	}
	for _, test := range cases {
		t.Run(test.label, func(t *testing.T) {
			t.Parallel()
			observer := servicecontrol.NewJobObserverForTest("alpha.service", ":1.2")
			observer.Deliver(":1.2", testJobPrefix+"4", 4, "alpha.service", test.label)
			outcome, nativeResult, limitation := observer.Wait(t.Context(), nil, testJobPrefix+"4")
			if outcome != test.outcome || nativeResult != test.label || limitation != "" {
				t.Fatalf("outcome=%s native=%q limitation=%q", outcome, nativeResult, limitation)
			}
		})
	}
}

func TestObserverNeverConvertsLostEvidenceToSuccess(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		prepare func(*servicecontrol.JobObserverForTest)
	}{
		{"owner-replaced", func(observer *servicecontrol.JobObserverForTest) {
			observer.Deliver(":1.2", testJobPrefix+"4", 4, "alpha.service", "done")
			observer.ManagerChanged(":1.2", ":1.3")
		}},
		{"overflow", func(observer *servicecontrol.JobObserverForTest) {
			for index := range 65 {
				id := uint32(index + 1)
				observer.Deliver(":1.2", testJobPrefix+strconv.FormatUint(uint64(id), 10), id, "alpha.service", "done")
			}
		}},
		{"inconsistent-job-id", func(observer *servicecontrol.JobObserverForTest) {
			observer.Deliver(":1.2", testJobPrefix+"4", 9, "alpha.service", "done")
		}},
		{"oversized-result", func(observer *servicecontrol.JobObserverForTest) {
			observer.Deliver(":1.2", testJobPrefix+"4", 4, "alpha.service", strings.Repeat("x", 65))
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			observer := servicecontrol.NewJobObserverForTest("alpha.service", ":1.2")
			test.prepare(observer)
			outcome, nativeResult, limitation := observer.Wait(t.Context(), nil, testJobPrefix+"4")
			if outcome != v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN || nativeResult != "" ||
				limitation == "" {
				t.Fatalf("outcome=%s native=%q limitation=%q", outcome, nativeResult, limitation)
			}
		})
	}
}

func TestCallerCancellationAndDisconnectRemainUnknown(t *testing.T) {
	t.Parallel()
	t.Run("caller-stopped-waiting", func(t *testing.T) {
		t.Parallel()
		observer := servicecontrol.NewJobObserverForTest("alpha.service", ":1.2")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		outcome, nativeResult, limitation := observer.Wait(ctx, nil, testJobPrefix+"4")
		if outcome != v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN || nativeResult != "" ||
			!strings.Contains(limitation, "not canceled") {
			t.Fatalf("outcome=%s native=%q limitation=%q", outcome, nativeResult, limitation)
		}
	})
	t.Run("bus-disconnected", func(t *testing.T) {
		t.Parallel()
		observer := servicecontrol.NewJobObserverForTest("alpha.service", ":1.2")
		disconnected := make(chan struct{})
		close(disconnected)
		outcome, nativeResult, limitation := observer.Wait(t.Context(), disconnected, testJobPrefix+"4")
		if outcome != v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN || nativeResult != "" ||
			limitation == "" {
			t.Fatalf("outcome=%s native=%q limitation=%q", outcome, nativeResult, limitation)
		}
	})
}

func TestSubmissionErrorsKeepUncertaintyAndNeverExposeNativeBodies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		err        error
		submission v1.ServiceControlSubmission
		outcome    v1.ServiceControlOutcome
	}{
		{
			"no-reply",
			dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply", Body: []any{"secret-body"}},
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN,
		},
		{
			"deadline",
			context.DeadlineExceeded,
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN,
		},
		{
			"transport",
			errors.New("secret-body"),
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN,
		},
		{
			"unclassified-native",
			dbus.Error{Name: "org.freedesktop.DBus.Error.Failed", Body: []any{"secret-body"}},
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN,
		},
		{
			"native-denial",
			dbus.Error{Name: "org.freedesktop.DBus.Error.AccessDenied", Body: []any{"secret-body"}},
			v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_NOT_SUBMITTED,
			v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			result := servicecontrol.SubmissionErrorForTest(test.err)
			if result.GetSubmission() != test.submission || result.GetOutcome() != test.outcome ||
				result.GetJob() != "" {
				t.Fatalf(
					"submission=%s outcome=%s job=%q",
					result.GetSubmission(),
					result.GetOutcome(),
					result.GetJob(),
				)
			}
			if result.GetNativeResult() != "" ||
				strings.Contains(strings.Join(result.GetLimitations(), " "), "secret-body") {
				t.Fatal("non-completion error leaked as completion evidence or native body")
			}
		})
	}
}
