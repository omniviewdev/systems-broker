package homebrewexec

import (
	"errors"
	"testing"
)

func TestNativeAdmissionRejectsUnknownGitBeforeSelectionOrExecution(t *testing.T) {
	t.Parallel()
	engine := &Engine{
		config:   Config{AllowQueries: true, AllowFormulaUpgrades: true},
		identity: Identity{ControlsReviewed: true},
	}
	if snapshot, err := engine.Query(t.Context()); !errors.Is(err, errNativeGitUnvalidated) || snapshot != nil {
		t.Fatalf("query with unknown selected Git: snapshot=%v error=%v", snapshot, err)
	}
	result, err := engine.Upgrade(nil, Output{})
	if !errors.Is(err, errNativeGitUnvalidated) || result.Started || result.Exited {
		t.Fatalf("upgrade reached selection or execution without selected Git proof: result=%+v error=%v", result, err)
	}
}
