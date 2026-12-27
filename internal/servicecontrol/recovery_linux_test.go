//go:build linux

package servicecontrol //nolint:testpackage // Exercises the private native evidence classifier.

import (
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/services"
)

func TestRestartRecoveryRequiresNewNativeEvidence(t *testing.T) {
	t.Parallel()
	failed := services.SystemdState{
		Active: new("failed"), Sub: new("failed"), Change: new(uint64(20)), Exit: new(uint64(19)),
		Invocation: [16]byte{1}, InvocationKnown: true, Coherent: true,
	}
	running := services.SystemdState{
		Active: new("active"), Sub: new("running"), Change: new(uint64(30)), ActiveEnter: new(uint64(30)),
		Invocation: [16]byte{2}, InvocationKnown: true, Coherent: true,
	}
	cases := []struct {
		name   string
		before services.SystemdState
		after  services.SystemdState
		change func(*services.SystemdState)
		want   v1.ServiceControlRecovery
	}{
		{name: "unchanged old process", before: running, after: running},
		{name: "unchanged invocation with later active timestamp", before: running, after: running,
			change: func(s *services.SystemdState) { s.ActiveEnter = new(uint64(31)) }},
		{name: "running new invocation", before: failed, after: running,
			want: v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_RUNNING},
		{name: "oneshot exited", before: failed, after: running,
			change: func(s *services.SystemdState) { s.Sub = new("exited") }},
		{name: "torn activation", before: failed, after: running,
			change: func(s *services.SystemdState) { s.Coherent = false }},
		{name: "old failed invocation with a state notification", before: failed, after: failed,
			change: func(s *services.SystemdState) { s.Change = new(uint64(31)) }},
		{name: "new failed exit observed", before: failed, after: failed, change: func(s *services.SystemdState) {
			s.Change, s.Exit = new(uint64(31)), new(uint64(30))
		}, want: v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_FAILED_AGAIN},
		{name: "existing starting process becomes ready without a new invocation", before: services.SystemdState{
			Active: new("activating"), Sub: new("start"), Change: new(uint64(20)),
			ActiveEnter: new(uint64(0)), Coherent: true,
		}, after: running},
		{name: "auto restart pending", before: failed, after: failed,
			change: func(s *services.SystemdState) { s.Active, s.Sub = new("activating"), new("auto-restart") }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if test.change != nil {
				test.change(&test.after)
			}
			if got := classifyRecovery(test.before, test.after); got != test.want {
				t.Fatalf("recovery = %v, want %v", got, test.want)
			}
		})
	}
}
