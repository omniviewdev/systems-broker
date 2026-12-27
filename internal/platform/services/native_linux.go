//go:build linux

package services

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	systemdDestination                 = "org.freedesktop.systemd1"
	systemdManagerPath dbus.ObjectPath = "/org/freedesktop/systemd1"
	propertyTimeout                    = 300 * time.Millisecond
	propertyWorkers                    = 4
)

// unitEntry matches Manager.ListUnits's documented a(ssssssouso) signature.
type unitEntry struct {
	Name        string
	Description string
	LoadState   string
	ActiveState string
	SubState    string
	Following   string
	Path        dbus.ObjectPath
	JobID       uint32
	JobType     string
	JobPath     dbus.ObjectPath
}

type details struct {
	pid             uint32
	requires, wants []string
	failed, limited bool
}

func collectServices(ctx, caller context.Context) (*v1.Batch, error) {
	start := time.Now()
	conn, err := connectSystemBus(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var units []unitEntry
	listErr := conn.Object(systemdDestination, systemdManagerPath).
		CallWithContext(ctx, "org.freedesktop.systemd1.Manager.ListUnits", dbus.FlagNoAutoStart).
		Store(&units)
	if listErr != nil {
		return nil, busError(ctx, listErr, "list systemd units")
	}
	batch := &v1.Batch{
		Metadata: &v1.Metadata{
			Source:           "linux:systemd-system-bus",
			ObservedUnixNano: time.Now().UnixNano(),
			Limitations: []string{
				"Loaded system-manager .service units only; inactive unloaded unit files and per-user managers are not enumerated",
				"Runtime polling observes sampled state; transitions between samples are not an event history",
			},
		},
		Kind:                    v1.EventKind_SNAPSHOT,
		SyncState:               v1.SyncState_SYNCHRONIZED,
		SourceType:              "snapshot",
		CollectionStartUnixNano: start.UnixNano(),
	}
	selected := selectUnits(batch, units)
	results := readUnitDetails(ctx, conn, selected)
	if callerErr := caller.Err(); callerErr != nil {
		return nil, nativeError(callerErr, "systemd service collection")
	}
	appendUnitRecords(batch, selected, results)
	if ctx.Err() != nil {
		partial(batch, "Five-second collection budget reached after unit enumeration")
	}
	batch.CollectionEndUnixNano = time.Now().UnixNano()
	return batch, nil
}

func selectUnits(batch *v1.Batch, units []unitEntry) []*unitEntry {
	if len(units) > maxServices {
		units = units[:maxServices]
		partial(batch, "Native unit scan limit of 65536 reached")
	}
	selected := make([]*unitEntry, 0, len(units))
	for index := range units {
		unit := &units[index]
		if !strings.HasSuffix(unit.Name, ".service") {
			continue
		}
		if !validUnit(unit) {
			partial(batch, "Some systemd units contained invalid or oversized structured fields")
			continue
		}
		selected = append(selected, unit)
	}
	slices.SortFunc(selected, func(left, right *unitEntry) int { return strings.Compare(left.Name, right.Name) })
	return selected
}

func readUnitDetails(ctx context.Context, conn *dbus.Conn, selected []*unitEntry) []details {
	results := make([]details, len(selected))
	jobs := make(chan int, propertyWorkers)
	var workers sync.WaitGroup
	for range min(propertyWorkers, len(selected)) {
		workers.Go(func() {
			for index := range jobs {
				if ctx.Err() != nil || conn.Context().Err() != nil {
					results[index].failed = true
					continue
				}
				results[index] = readDetails(ctx, conn, selected[index].Path)
			}
		})
	}
	for index := range selected {
		select {
		case jobs <- index:
		case <-ctx.Done():
			results[index].failed = true
		}
	}
	close(jobs)
	workers.Wait()
	return results
}

func appendUnitRecords(batch *v1.Batch, selected []*unitEntry, results []details) {
	failed := 0
	budget := maxRelationshipTotal
	batch.Records = make([]*v1.Record, 0, len(selected))
	for index, unit := range selected {
		detail := &results[index]
		if detail.failed {
			failed++
		}
		if detail.limited {
			partial(batch, "Per-service relationship limit reached")
		}
		if len(detail.requires) > budget {
			detail.requires = detail.requires[:budget]
			partial(batch, "Collection relationship limit reached")
		}
		budget -= len(detail.requires)
		if len(detail.wants) > budget {
			detail.wants = detail.wants[:budget]
			partial(batch, "Collection relationship limit reached")
		}
		budget -= len(detail.wants)
		batch.Records = append(batch.Records, serviceRecord(&v1.Service{
			Name:        unit.Name,
			Description: unit.Description,
			LoadState:   unit.LoadState,
			ActiveState: unit.ActiveState,
			SubState:    unit.SubState,
			MainPid:     detail.pid,
			Requires:    detail.requires,
			Wants:       detail.wants,
			Manager:     managerSystemd,
			Scope:       "system",
		}))
	}
	if failed > 0 {
		partial(
			batch,
			fmt.Sprintf(
				"Properties unavailable for %d service units (permission, disappearance, native error or collection deadline); absent MainPID and relationships are unknown, not confirmed empty",
				failed,
			),
		)
	}
}

func validUnit(unit *unitEntry) bool {
	if !unit.Path.IsValid() || !strings.HasPrefix(string(unit.Path), "/org/freedesktop/systemd1/unit/") {
		return false
	}
	for _, value := range []string{unit.Name, unit.Description, unit.LoadState, unit.ActiveState, unit.SubState} {
		if len(value) > maxTextBytes || !utf8.ValidString(value) || strings.IndexByte(value, 0) >= 0 {
			return false
		}
	}
	return true
}

func readDetails(ctx context.Context, conn *dbus.Conn, path dbus.ObjectPath) details {
	result := details{}
	read := func(iface, property string) (any, error) {
		if ctx.Err() != nil {
			return nil, nativeError(ctx.Err(), "read systemd "+property)
		}
		if conn.Context().Err() != nil {
			return nil, extension.Status(
				v1.Code_TRANSPORT,
				"Local system bus connection closed while reading %s",
				property,
			)
		}
		bounded, cancel := context.WithTimeout(ctx, propertyTimeout)
		defer cancel()
		var value dbus.Variant
		// Get only named properties. GetAll(Service) would unnecessarily read
		// environment variables and other sensitive service configuration.
		err := conn.Object(systemdDestination, path).
			CallWithContext(bounded, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, iface, property).
			Store(&value)
		if err != nil {
			return nil, busError(bounded, err, "read systemd "+property)
		}
		return value.Value(), nil
	}
	if value, err := read("org.freedesktop.systemd1.Service", "MainPID"); err != nil {
		result.failed = true
	} else if result.pid, err = mainPID(value); err != nil {
		result.failed = true
	}
	for _, property := range []string{propertyRequires, "Wants"} {
		value, err := read("org.freedesktop.systemd1.Unit", property)
		if err != nil {
			result.failed = true
			continue
		}
		values, limited, err := relationships(value)
		if err != nil {
			result.failed = true
			continue
		}
		result.limited = result.limited || limited
		if property == propertyRequires {
			result.requires = values
		} else {
			result.wants = values
		}
	}
	return result
}
