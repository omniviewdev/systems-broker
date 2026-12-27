//go:build linux

package services //nolint:testpackage // Exercises the native service identity bracket.

import (
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestServiceProcessesRejectsRecreatedSystemdIdentity(t *testing.T) {
	t.Parallel()
	before := systemdMembershipUnit{
		object:     "/org/freedesktop/systemd1/unit/selected_2eservice",
		group:      "/system.slice/selected.service",
		id:         20,
		invocation: [16]byte{1},
	}
	for _, test := range []struct {
		name   string
		change func(*systemdMembershipUnit) error
	}{
		{"restarted with same cgroup", func(after *systemdMembershipUnit) error { after.invocation[0]++; return nil }},
		{"recreated group at same path", func(after *systemdMembershipUnit) error { after.id++; return nil }},
		{"manager replaced", func(_ *systemdMembershipUnit) error {
			return extension.Status(v1.Code_STALE_IDENTITY, "manager replaced")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			after := before
			var managerErr error
			err := verifySystemdMembership(
				func() (systemdMembershipUnit, error) { return after, nil },
				func(observed systemdMembershipUnit) error {
					if before != observed {
						t.Fatal("read an unqualified cgroup")
					}
					managerErr = test.change(&after)
					return nil
				},
				func() error { return managerErr },
			)
			if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != v1.Code_STALE_IDENTITY {
				t.Fatalf("membership accepted changed native identity: %v", err)
			}
		})
	}
}
