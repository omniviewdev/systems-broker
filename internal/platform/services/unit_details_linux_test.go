//go:build linux

package services //nolint:testpackage // Verifies the private exit-evidence reads across a native restart.

import "testing"

type serviceExitFixture struct {
	notes       []string
	replacement uint64
	reads       int
}

func (f *serviceExitFixture) read(_ string, name string) (any, error) {
	switch name {
	case "ExecMainExitTimestampMonotonic":
		value := uint64(10)
		if f.reads != 0 {
			value = f.replacement
		}
		f.reads++
		return value, nil
	case "ExecMainCode":
		return int32(1), nil
	case "ExecMainStatus":
		return int32(0), nil
	case "ExecMainExitTimestamp":
		return uint64(1700000000000000), nil
	}
	var absent any // The fixture models a property the unit does not export.
	return absent, nil
}

func TestSelectedExitEvidenceDoesNotCrossRestart(t *testing.T) {
	t.Parallel()
	for _, stamp := range []uint64{10, 11} {
		fixture := &serviceExitFixture{replacement: stamp}
		reader := systemdProperties{read: fixture.read, notes: &fixture.notes}
		code, status, realtime := reader.exit()
		if stamp == 10 {
			if code == nil || *code != 1 || status == nil || *status != 0 ||
				realtime == nil || *realtime != 1700000000000000 {
				t.Fatalf("stable exit lost native evidence: code=%v status=%v realtime=%v", code, status, realtime)
			}
		} else if code != nil || status != nil || realtime != nil || len(fixture.notes) == 0 {
			t.Fatal("inspection combined exit evidence across executions")
		}
	}
}
