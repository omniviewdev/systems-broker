//go:build linux

package services //nolint:testpackage // Verifies the private exit-evidence reads across a native restart.

import (
	"context"
	"testing"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type serviceExitFixture struct {
	dbus.BusObject
	replacement uint64
	reads       int
}

func (f *serviceExitFixture) CallWithContext(_ context.Context, _ string, _ dbus.Flags, args ...any) *dbus.Call {
	var value any
	switch args[1] {
	case "ExecMainExitTimestampMonotonic":
		value = uint64(10)
		if f.reads != 0 {
			value = f.replacement
		}
		f.reads++
	case "ExecMainCode":
		value = int32(1)
	case "ExecMainStatus":
		value = int32(0)
	}
	return &dbus.Call{Body: []any{dbus.MakeVariant(value)}}
}

func TestSelectedExitEvidenceDoesNotCrossRestart(t *testing.T) {
	t.Parallel()
	for _, stamp := range []uint64{10, 11} {
		details := &v1.ServiceUnitDetails{}
		reader := unitDetailReader{ctx: t.Context(), object: &serviceExitFixture{replacement: stamp}, details: details}
		reader.readExitStatus()
		if stamp == 10 {
			if details.GetExecMainCode() != 1 || details.ExecMainStatus == nil || *details.ExecMainStatus != 0 {
				t.Fatalf("stable exit lost observed zero status: %v", details)
			}
		} else if details.ExecMainCode != nil || details.ExecMainStatus != nil || len(details.GetLimitations()) == 0 {
			t.Fatalf("inspection combined exit evidence across executions: %v", details)
		}
	}
}
