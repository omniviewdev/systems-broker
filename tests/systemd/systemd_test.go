//go:build integration && linux

package systemd_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const (
	managerDestination = "org.freedesktop.systemd1"
	managerInterface   = "org.freedesktop.systemd1.Manager"
	managerPath        = dbus.ObjectPath("/org/freedesktop/systemd1")
)

// These structures are the native StartTransientUnit a(sv), a(sasb), and
// a(sa(sv)) signatures. They do not emulate the service manager.
type property struct {
	Name  string
	Value dbus.Variant
}

type execCommand struct {
	Path          string
	Arguments     []string
	IgnoreFailure bool
}

type auxiliaryUnit struct {
	Name       string
	Properties []property
}

type nativeUnit struct {
	LoadState   string
	ActiveState string
	SubState    string
	MainPID     uint32
}

type testUnits struct {
	main     string
	required string
	wanted   string
}

func TestSystemdNativeServices(t *testing.T) {
	if os.Getenv("BROKER_SYSTEMD_LIVE") != "1" {
		t.Skip("requires isolated real systemd: bash tests/systemd/run.sh; skip is not runtime evidence")
	}
	comm, err := os.ReadFile("/proc/1/comm")
	if err != nil || strings.TrimSpace(string(comm)) != "systemd" {
		t.Fatalf("requires actual systemd PID 1: comm=%q error=%v", comm, err)
	}
	binary := os.Getenv("BROKER_TEST_LOCAL_BINARY")
	if binary == "" {
		t.Fatal("BROKER_TEST_LOCAL_BINARY must name the normal module-built broker")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Fatalf("connect actual system bus: %v", err)
	}
	t.Cleanup(func() {
		if err := bus.Close(); err != nil {
			t.Errorf("close infrastructure D-Bus connection: %v", err)
		}
	})
	version, err := readProperty(ctx, bus, managerPath, managerInterface, "Version")
	if err != nil {
		t.Fatalf("read native systemd version: %v", err)
	}
	t.Logf("actual systemd manager version: %v", version)

	units := createUnits(t, ctx, bus)
	name, required, wanted := units.main, units.required, units.wanted
	native := awaitNative(t, ctx, bus, name, "active")
	broker, err := client.Local(ctx, binary, &client.LocalOptions{})
	if err != nil {
		t.Fatalf("start normal broker through SDK: %v", err)
	}
	t.Cleanup(func() {
		if err := broker.Close(); err != nil {
			t.Errorf("close SDK broker: %v", err)
		}
	})
	listed := listService(t, ctx, broker, name)
	assertService(t, listed, name, native, required, wanted)
	got, err := broker.Call(ctx, &v1.Request{Probe: "services", Operation: v1.Operation_GET, Id: name})
	if err != nil || got == nil || len(got.Records) != 1 {
		t.Fatalf("SDK GET service: batch=%v error=%v", got, err)
	}
	assertService(t, got.Records[0].GetService(), name, native, required, wanted)

	_, err = broker.Call(ctx, &v1.Request{Probe: "services", Operation: v1.Operation_EXECUTE, Id: name})
	var status *client.Error
	if !errors.As(err, &status) || (status.Code != v1.Code_POLICY_DENIED && status.Code != v1.Code_UNSUPPORTED) {
		t.Fatalf("normal broker must reject service control: %v", err)
	}
	if current, err := inspectUnit(ctx, bus, name); err != nil || current != native {
		t.Fatalf("rejected broker action changed service: before=%+v after=%+v error=%v", native, current, err)
	}

	assertWatchChanges(t, ctx, bus, broker, units, native)
	t.Logf("SDK proved List/GET/MainPID/Requires/Wants and watch active -> inactive -> active for %s", name)
	t.Run("native unit inventory", func(t *testing.T) {
		assertUnitInventory(t, ctx, bus, broker, units)
	})
	t.Run("native failure history and recovery", func(t *testing.T) {
		assertFailedServiceRecovery(t, ctx, bus, binary, name)
	})
}

func createUnits(t *testing.T, ctx context.Context, bus *dbus.Conn) testUnits {
	t.Helper()
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		t.Fatal(err)
	}
	prefix := "broker-live-" + hex.EncodeToString(token[:])
	units := testUnits{
		main:     prefix + ".service",
		required: prefix + "-required.service",
		wanted:   prefix + "-wanted.service",
	}
	names := []string{units.required, units.wanted, units.main}
	refs := make(map[string]bool)
	// Registered after bus cleanup, so the infrastructure peer stays alive
	// until all units are stopped and references have been released.
	t.Cleanup(func() { cleanupUnits(t, bus, names, refs) })
	for _, unit := range names {
		properties := []property{
			{Name: "Description", Value: dbus.MakeVariant("systems-broker native test " + unit)},
			{Name: "Type", Value: dbus.MakeVariant("simple")},
			{
				Name:  "ExecStart",
				Value: dbus.MakeVariant([]execCommand{{Path: "/bin/sleep", Arguments: []string{"/bin/sleep", "300"}}}),
			},
		}
		if unit == units.main {
			properties = append(properties,
				property{Name: "Requires", Value: dbus.MakeVariant([]string{units.required})},
				property{Name: "Wants", Value: dbus.MakeVariant([]string{units.wanted})},
			)
		}
		var job dbus.ObjectPath
		if err := bus.Object(managerDestination, managerPath).
			CallWithContext(ctx, managerInterface+".StartTransientUnit", 0, unit, "fail", properties, []auxiliaryUnit{}).
			Store(&job); err != nil {
			t.Fatalf("start native transient unit %s: %v", unit, err)
		}
		// RefUnit prevents garbage collection after StopUnit, so the watch
		// must prove an inactive UPDATE instead of accepting a deletion.
		if err := bus.Object(managerDestination, managerPath).
			CallWithContext(ctx, managerInterface+".RefUnit", 0, unit).
			Err; err != nil {
			t.Fatalf("hold transient unit %s: %v", unit, err)
		}
		refs[unit] = true
		awaitNative(t, ctx, bus, unit, "active")
	}
	return units
}

func assertWatchChanges(
	t *testing.T,
	ctx context.Context,
	bus *dbus.Conn,
	broker *client.Client,
	units testUnits,
	native nativeUnit,
) {
	t.Helper()
	name, required, wanted := units.main, units.required, units.wanted
	watch, err := broker.Watch(ctx, &v1.Request{Probe: "services", Operation: v1.Operation_WATCH, IntervalMs: 250})
	if err != nil {
		t.Fatalf("SDK service watch: %v", err)
	}
	t.Cleanup(func() {
		if err := watch.Close(); err != nil {
			t.Errorf("close SDK watch: %v", err)
		}
	})
	var view client.View
	for {
		batch := receive(t, ctx, watch, &view)
		if batch.Kind == v1.EventKind_SNAPSHOT_END {
			break
		}
	}
	assertService(t, serviceFromView(t, &view, name), name, native, required, wanted)
	controlUnit(t, ctx, bus, "StopUnit", name)
	inactive := awaitNative(t, ctx, bus, name, "inactive")
	awaitUpdate(t, ctx, watch, &view, name, inactive, required, wanted)
	controlUnit(t, ctx, bus, "StartUnit", name)
	restarted := awaitNative(t, ctx, bus, name, "active")
	if restarted.MainPID == native.MainPID {
		t.Fatalf("restart did not replace native MainPID %d", native.MainPID)
	}
	awaitUpdate(t, ctx, watch, &view, name, restarted, required, wanted)
}

func readProperty(ctx context.Context, bus *dbus.Conn, path dbus.ObjectPath, iface, name string) (any, error) {
	var value dbus.Variant
	err := bus.Object(managerDestination, path).
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, iface, name).
		Store(&value)
	return value.Value(), err
}

func inspectUnit(ctx context.Context, bus *dbus.Conn, name string) (nativeUnit, error) {
	var result nativeUnit
	var path dbus.ObjectPath
	if err := bus.Object(managerDestination, managerPath).
		CallWithContext(ctx, managerInterface+".GetUnit", dbus.FlagNoAutoStart, name).
		Store(&path); err != nil {
		return result, err
	}
	for _, field := range []struct {
		name string
		dst  *string
	}{{"LoadState", &result.LoadState}, {"ActiveState", &result.ActiveState}, {"SubState", &result.SubState}} {
		value, err := readProperty(ctx, bus, path, "org.freedesktop.systemd1.Unit", field.name)
		if err != nil {
			return result, err
		}
		text, ok := value.(string)
		if !ok {
			return result, fmt.Errorf("%s has native type %T", field.name, value)
		}
		*field.dst = text
	}
	value, err := readProperty(ctx, bus, path, "org.freedesktop.systemd1.Service", "MainPID")
	if err != nil {
		return result, err
	}
	pid, ok := value.(uint32)
	if !ok {
		return result, fmt.Errorf("MainPID has native type %T", value)
	}
	result.MainPID = pid
	return result, nil
}

func awaitNative(t *testing.T, ctx context.Context, bus *dbus.Conn, name, state string) nativeUnit {
	t.Helper()
	result, err := waitNative(ctx, bus, name, state)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func waitNative(ctx context.Context, bus *dbus.Conn, name, state string) (nativeUnit, error) {
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var last nativeUnit
	var err error
	for {
		last, err = inspectUnit(wait, bus, name)
		if err == nil && last.ActiveState == state &&
			((state == "active" && last.MainPID != 0) ||
				((state == "inactive" || state == "failed") && last.MainPID == 0)) {
			return last, nil
		}
		select {
		case <-wait.Done():
			return last, fmt.Errorf(
				"native unit %s failed to reach %s: last=%+v error=%v: %w",
				name,
				state,
				last,
				err,
				wait.Err(),
			)
		case <-ticker.C:
		}
	}
}

func controlUnit(t *testing.T, ctx context.Context, bus *dbus.Conn, method, name string) {
	t.Helper()
	var job dbus.ObjectPath
	if err := bus.Object(managerDestination, managerPath).
		CallWithContext(ctx, managerInterface+"."+method, 0, name, "replace").
		Store(&job); err != nil {
		t.Fatalf("native %s %s: %v", method, name, err)
	}
}

func cleanupUnits(t *testing.T, bus *dbus.Conn, names []string, refs map[string]bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for i := len(names) - 1; i >= 0; i-- {
		name := names[i]
		var job dbus.ObjectPath
		err := bus.Object(managerDestination, managerPath).
			CallWithContext(ctx, managerInterface+".StopUnit", 0, name, "replace").
			Store(&job)
		if err != nil && !noSuchUnit(err) {
			t.Errorf("cleanup StopUnit %s: %v", name, err)
		}
	}
	for _, name := range names {
		if refs[name] {
			if _, err := waitNative(ctx, bus, name, "inactive"); err != nil {
				t.Errorf("cleanup stop completion: %v", err)
			}
			if err := bus.Object(managerDestination, managerPath).
				CallWithContext(ctx, managerInterface+".UnrefUnit", 0, name).
				Err; err != nil {
				t.Errorf("cleanup UnrefUnit %s: %v", name, err)
			}
		}
	}
}

func noSuchUnit(err error) bool {
	var status dbus.Error
	return errors.As(err, &status) && status.Name == "org.freedesktop.systemd1.NoSuchUnit"
}

func listService(t *testing.T, ctx context.Context, broker *client.Client, name string) *v1.Service {
	t.Helper()
	query := &v1.Request{Probe: "services", Operation: v1.Operation_LIST, Limit: 64}
	seen := make(map[string]bool)
	var found *v1.Service
	for range 1024 {
		batch, err := broker.Call(ctx, query)
		if err != nil || batch == nil {
			t.Fatalf("SDK service list: batch=%v error=%v", batch, err)
		}
		if batch.Metadata == nil || batch.Metadata.Source != "linux:systemd-system-bus" || batch.Metadata.Partial {
			t.Fatalf("expected complete native service list provenance: %v", batch.Metadata)
		}
		for _, record := range batch.Records {
			service := record.GetService()
			if service == nil || record.Id != service.Name {
				t.Fatalf("malformed structured service record: %v", record)
			}
			if service.Name == name {
				if found != nil {
					t.Fatalf("duplicate service %s", name)
				}
				found = service
			}
		}
		if batch.NextCursor == "" {
			if found == nil {
				t.Fatalf("SDK list omitted actual transient service %s", name)
			}
			return found
		}
		if seen[batch.NextCursor] {
			t.Fatal("SDK service list repeated pagination cursor")
		}
		seen[batch.NextCursor] = true
		query.Cursor = batch.NextCursor
	}
	t.Fatal("service pagination exceeded 65536 records")
	return nil
}

func assertService(t *testing.T, service *v1.Service, name string, native nativeUnit, required, wanted string) {
	t.Helper()
	if service == nil || service.Name != name || service.Manager != "systemd" ||
		service.Description != "systems-broker native test "+name ||
		service.LoadState != native.LoadState ||
		service.ActiveState != native.ActiveState ||
		service.SubState != native.SubState ||
		service.MainPid != native.MainPID {
		t.Fatalf("SDK service differs from native D-Bus: got=%v native=%+v", service, native)
	}
	if !slices.Contains(service.Requires, required) || !slices.Contains(service.Wants, wanted) {
		t.Fatalf("SDK omitted native service relationships: %v", service)
	}
}

func receive(t *testing.T, ctx context.Context, watch *client.Subscription, view *client.View) *v1.Batch {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	batch, err := watch.Recv(wait)
	if err != nil || batch == nil {
		t.Fatalf("SDK watch receive: batch=%v error=%v", batch, err)
	}
	if batch.Kind == v1.EventKind_GAP || batch.Kind == v1.EventKind_RESET || batch.Lost != 0 ||
		batch.SyncState != v1.SyncState_SYNCHRONIZED {
		t.Fatalf("isolated native service watch lost synchronization: %v", batch)
	}
	if err := view.Apply(batch); err != nil {
		t.Fatalf("SDK service watch reconstruction: %v", err)
	}
	return batch
}

func serviceFromView(t *testing.T, view *client.View, name string) *v1.Service {
	t.Helper()
	records, _, _, _ := view.Snapshot()
	for _, record := range records {
		if record.Id == name {
			return record.GetService()
		}
	}
	t.Fatalf("SDK reconstructed watch omitted %s", name)
	return nil
}

func awaitUpdate(
	t *testing.T,
	ctx context.Context,
	watch *client.Subscription,
	view *client.View,
	name string,
	native nativeUnit,
	required, wanted string,
) {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		batch := receive(t, wait, watch, view)
		for _, record := range batch.Records {
			if record.Id != name {
				continue
			}
			if batch.Kind != v1.EventKind_UPDATE {
				t.Fatalf("retained service transition must be UPDATE, got %s", batch.Kind)
			}
			service := record.GetService()
			if service == nil || service.ActiveState != native.ActiveState || service.MainPid != native.MainPID {
				continue // Intermediate real manager states may span polling samples.
			}
			assertService(t, service, name, native, required, wanted)
			assertService(t, serviceFromView(t, view, name), name, native, required, wanted)
			return
		}
	}
}
