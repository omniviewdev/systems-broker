//go:build integration && linux

package systemd_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func assertUnitInventory(t *testing.T, ctx context.Context, bus *dbus.Conn, broker *client.Client, units testUnits) {
	t.Helper()
	base, _ := strings.CutSuffix(units.main, ".service")
	oneshot, timer := base+"-once.service", base+"-once.timer"
	startInventoryFixtures(t, ctx, bus, oneshot, timer)

	call := func(name string) *v1.ServiceUnit {
		t.Helper()
		batch, err := broker.Call(ctx, &v1.Request{Probe: "service-units", Operation: v1.Operation_GET, Id: name})
		if err != nil || len(batch.GetRecords()) != 1 {
			t.Fatalf("native unit GET %s: %v, %v", name, batch, err)
		}
		unit := batch.GetRecords()[0].GetServiceUnit()
		if unit.GetName() != name || unit.GetManager() != "systemd" || unit.GetScope() != "system" ||
			unit.GetManagerGeneration() == "" || unit.GetDetails() == nil {
			t.Fatalf("invalid selected unit: %v", unit)
		}
		return unit
	}
	if selected := call(oneshot); selected.GetDetails().GetServiceType() != "oneshot" ||
		selected.GetDetails().MainPid == nil || selected.GetDetails().GetMainPid() != 0 {
		t.Fatalf("native oneshot details: %v", selected)
	}
	if selected := call(
		timer,
	); selected.GetKind() != "timer" || !slices.Contains(selected.GetDetails().GetTriggers(), oneshot) ||
		selected.GetDetails().GetNextElapseMonotonicUs() == 0 ||
		selected.GetDetails().GetNextElapseEstimatedRealtimeUs() == 0 {
		t.Fatalf("native timer details: %v", selected)
	}

	first, firstView := unitWatchCut(t, ctx, broker)
	second, secondView := unitWatchCut(t, ctx, broker)
	firstToken, firstErr := firstView.ResumeToken()
	secondToken, secondErr := secondView.ResumeToken()
	if firstErr != nil || secondErr != nil {
		t.Fatalf("native watch cut did not commit: %v, %v", firstErr, secondErr)
	}
	if firstToken.SourceGeneration == secondToken.SourceGeneration {
		t.Fatal("independent native attachments share a continuity generation")
	}
	for _, view := range []*client.View{firstView, secondView} {
		for _, id := range []string{units.main, oneshot, timer} {
			unit := inventoryFromView(t, view, id)
			if unit.GetDetails() != nil || unit.GetLoadState() != "loaded" {
				t.Fatalf("watch cut leaked selected details or lost unit: %v", unit)
			}
		}
	}

	controlUnit(t, ctx, bus, "StopUnit", units.main)
	awaitNative(t, ctx, bus, units.main, "inactive")
	for i, watch := range []*client.Subscription{first, second} {
		view := []*client.View{firstView, secondView}[i]
	updates:
		for {
			batch := receive(t, ctx, watch, view)
			for _, record := range batch.GetRecords() {
				unit := record.GetServiceUnit()
				if batch.GetKind() == v1.EventKind_UPDATE && unit.GetName() == units.main && unit.GetActiveState() == "inactive" {
					if unit.GetRevision() == 0 || batch.GetSourceType() != "event" {
						t.Fatalf("native update has no invalidation provenance: %v", batch)
					}
					break updates
				}
			}
		}
	}

	resume, err := broker.Watch(ctx, &v1.Request{
		Probe: "service-units", Operation: v1.Operation_WATCH, AfterSequence: firstToken.Sequence,
		InstanceId: firstToken.InstanceID, SourceGeneration: firstToken.SourceGeneration,
	})
	if err == nil {
		defer resume.Close()
		_, err = resume.Recv(ctx)
	}
	var status *client.Error
	if !errors.As(err, &status) || status.Code != v1.Code_RESYNC_REQUIRED {
		t.Fatalf("native replay must require a new cut: %v", err)
	}
}

func startInventoryFixtures(t *testing.T, ctx context.Context, bus *dbus.Conn, oneshot, timer string) {
	t.Helper()
	type monotonicTimer struct {
		Base   string
		Micros uint64
	}
	entries := []auxiliaryUnit{
		{Name: oneshot, Properties: []property{
			{Name: "Type", Value: dbus.MakeVariant("oneshot")},
			{Name: "RemainAfterExit", Value: dbus.MakeVariant(true)},
			{
				Name:  "ExecStart",
				Value: dbus.MakeVariant([]execCommand{{Path: "/bin/true", Arguments: []string{"/bin/true"}}}),
			},
		}},
		{Name: timer, Properties: []property{
			{
				Name:  "TimersMonotonic",
				Value: dbus.MakeVariant([]monotonicTimer{{Base: "OnActiveSec", Micros: 600_000_000}}),
			},
		}},
	}
	t.Cleanup(func() { cleanupUnits(t, bus, []string{oneshot, timer}, nil) })
	for _, entry := range entries {
		var job dbus.ObjectPath
		if err := bus.Object(managerDestination, managerPath).
			CallWithContext(ctx, managerInterface+".StartTransientUnit", 0, entry.Name, "fail", entry.Properties, []auxiliaryUnit{}).
			Store(&job); err != nil {
			t.Fatalf("start %s: %v", entry.Name, err)
		}
	}
	awaitFixtureSubstate(t, ctx, bus, oneshot, "exited")
	awaitFixtureSubstate(t, ctx, bus, timer, "waiting")
}

func awaitFixtureSubstate(t *testing.T, ctx context.Context, bus *dbus.Conn, name, substate string) {
	t.Helper()
	var path dbus.ObjectPath
	if err := bus.Object(managerDestination, managerPath).
		CallWithContext(ctx, managerInterface+".GetUnit", dbus.FlagNoAutoStart, name).Store(&path); err != nil {
		t.Fatalf("resolve %s after start: %v", name, err)
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		value, err := readProperty(bounded, bus, path, "org.freedesktop.systemd1.Unit", "SubState")
		if err != nil {
			t.Fatalf("read %s state: %v", name, err)
		}
		if value == substate {
			break
		}
		select {
		case <-bounded.Done():
			t.Fatalf("%s did not reach %s state: %v", name, substate, value)
		case <-ticker.C:
		}
	}
}

func unitWatchCut(t *testing.T, ctx context.Context, broker *client.Client) (*client.Subscription, *client.View) {
	t.Helper()
	watch, err := broker.Watch(ctx, &v1.Request{Probe: "service-units", Operation: v1.Operation_WATCH})
	if err != nil {
		t.Fatalf("attach native inventory watch: %v", err)
	}
	t.Cleanup(func() { _ = watch.Close() })
	view := &client.View{}
	for {
		batch := receive(t, ctx, watch, view)
		if batch.GetSourceType() != "event" || batch.GetSyncState() != v1.SyncState_SYNCHRONIZED {
			t.Fatalf("did not receive an authoritative native cut: %v", batch)
		}
		if batch.GetKind() == v1.EventKind_SNAPSHOT_END {
			if !batch.GetMetadata().GetEnumerationComplete() {
				t.Fatal("watch cut did not prove complete enumeration")
			}
			return watch, view
		}
	}
}

func inventoryFromView(t *testing.T, view *client.View, id string) *v1.ServiceUnit {
	t.Helper()
	records, _, _, _ := view.Snapshot()
	for _, record := range records {
		if record.GetId() == id {
			return record.GetServiceUnit()
		}
	}
	t.Fatalf("native inventory cut omitted %s", id)
	return nil
}
