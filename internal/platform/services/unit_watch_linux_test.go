//go:build linux

package services //nolint:testpackage // Exercises the private D-Bus signal reader and its queue boundary.

import (
	"errors"
	"testing"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestUnitSignalOverflowAbortsContinuity(t *testing.T) {
	t.Parallel()
	var aborted error
	signals := &unitSignals{
		ctx:   extension.WithResponseAbort(t.Context(), func(err error) { aborted = err }),
		queue: make(chan unitInvalidation, 1), lost: make(chan struct{}),
	}
	signals.owner.Store(":1.9")
	signal := &dbus.Signal{
		Sender:   ":1.9",
		Path:     dbus.ObjectPath(unitObjectPrefix + "example_40worker_2d0_2eservice"),
		Name:     propertySignal,
		Body:     []any{serviceInterface, map[string]dbus.Variant{}, []string{"MainPID"}},
		Sequence: 1,
	}
	signals.DeliverSignal("", "", signal)
	signal.Sequence++
	signals.DeliverSignal("", "", signal)
	status, ok := errors.AsType[*extension.Error](aborted)
	if !ok || status.Code != v1.Code_DATA_GAP || !errors.Is(signals.err(), aborted) {
		t.Fatalf("dropped signal did not abort with DATA_GAP: %v", aborted)
	}
	if change := <-signals.queue; change.name != "example@worker-0.service" || change.sequence != 1 {
		t.Fatalf("first signal = %+v", change)
	}
}

func TestUnitManagerReloadRequiresFreshCut(t *testing.T) {
	t.Parallel()
	signals := &unitSignals{ctx: t.Context(), queue: make(chan unitInvalidation, 1), lost: make(chan struct{})}
	signals.owner.Store(":1.9")
	reload := &dbus.Signal{Sender: ":1.10", Path: systemdManagerPath, Name: unitManagerInterface + ".Reloading"}
	signals.DeliverSignal("", "", reload)
	if err := signals.err(); err != nil {
		t.Fatalf("different sender invalidated watch: %v", err)
	}
	reload.Sender = ":1.9"
	signals.DeliverSignal("", "", reload)
	status, ok := errors.AsType[*extension.Error](signals.err())
	if !ok || status.Code != v1.Code_RESYNC_REQUIRED {
		t.Fatalf("manager reload did not invalidate watch: %v", signals.err())
	}
}
