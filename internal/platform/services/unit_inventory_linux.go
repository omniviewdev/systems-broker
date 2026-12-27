//go:build linux

package services

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const unitKindService = "service"

const managerSystemd = "systemd"

const (
	unitManagerInterface = "org.freedesktop.systemd1.Manager"
	unitInterface        = "org.freedesktop.systemd1.Unit"
	serviceInterface     = "org.freedesktop.systemd1.Service"
	timerInterface       = "org.freedesktop.systemd1.Timer"
	busInterface         = "org.freedesktop.DBus"
	busObjectPath        = dbus.ObjectPath("/org/freedesktop/DBus")
	unitObjectTree       = dbus.ObjectPath("/org/freedesktop/systemd1/unit")
	unitObjectPrefix     = string(unitObjectTree) + "/"
	maxInventoryUnits    = 8192
	busIDLength          = 32
)

// inventoryPatterns lists the unit types the inventory enumerates.
func inventoryPatterns() []string { return []string{"*.service", "*.timer"} }

func checkUnitInventory(ctx context.Context, assess bool) (v1.CapabilityStatus, string) {
	ctx, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	if !assess {
		conn, err := connectSystemBus(ctx)
		if err != nil {
			return unitCapabilityFailure(err)
		}
		defer conn.Close()
		if _, err = unitManagerOwner(ctx, conn); err != nil {
			return unitCapabilityFailure(err)
		}
		return v1.CapabilityStatus_CAP_NOT_ASSESSED, "Systemd is present; native visibility is assessed on attachment"
	}
	// Do not borrow the capabilities response's abort hook for this probe.
	cut := errors.New("native unit inventory cut established")
	err := (&unitInventory{}).WatchInventory(extension.WithResponseAbort(ctx, nil), func(*v1.Batch) error {
		return cut
	})
	if !errors.Is(err, cut) {
		return unitCapabilityFailure(err)
	}
	return v1.CapabilityStatus_AVAILABLE, "Loaded .service and .timer units in the system manager"
}

type unitManager struct {
	conn       *dbus.Conn
	owner      string
	generation string
}

func unitManagerOwner(ctx context.Context, conn *dbus.Conn) (string, error) {
	var owner string
	if err := conn.BusObject().
		CallWithContext(ctx, busInterface+".GetNameOwner", dbus.FlagNoAutoStart, systemdDestination).
		Store(&owner); err != nil {
		return "", busError(ctx, err, "resolve systemd manager owner")
	}
	if !strings.HasPrefix(owner, ":") || len(owner) > 255 || len(owner) < 3 {
		return "", extension.Status(v1.Code_TRANSPORT, "invalid systemd manager owner")
	}
	for _, ch := range owner[1:] {
		if (ch < '0' || ch > '9') && ch != '.' {
			return "", extension.Status(v1.Code_TRANSPORT, "invalid systemd manager owner")
		}
	}
	return owner, nil
}

func bindUnitManager(ctx context.Context, conn *dbus.Conn) (*unitManager, error) {
	owner, err := unitManagerOwner(ctx, conn)
	if err != nil {
		return nil, err
	}
	var id string
	if err = conn.BusObject().CallWithContext(ctx, busInterface+".GetId", dbus.FlagNoAutoStart).Store(&id); err != nil {
		return nil, busError(ctx, err, "resolve system bus identity")
	}
	if len(id) != busIDLength || strings.IndexFunc(id, func(ch rune) bool {
		return (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f')
	}) >= 0 {
		return nil, extension.Status(v1.Code_TRANSPORT, "invalid system bus identity")
	}
	return &unitManager{conn: conn, owner: owner, generation: id + "/" + owner}, nil
}

func (m *unitManager) verify(ctx context.Context) error {
	owner, err := unitManagerOwner(ctx, m.conn)
	if err != nil {
		if native, ok := errors.AsType[*extension.Error](err); !ok || native.Code != v1.Code_UNSUPPORTED {
			return err
		}
	}
	if owner != m.owner {
		return extension.Status(v1.Code_STALE_IDENTITY, "systemd manager ownership changed")
	}
	return nil
}

func (*unitInventory) Collect(ctx context.Context, q *v1.Request) (*v1.Batch, error) {
	ctx, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	id := q.GetId()
	patterns := inventoryPatterns()
	if q.GetOperation() == v1.Operation_GET {
		if !validInventoryName(id) {
			return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "expected an exact .service or .timer unit name")
		}
		patterns = []string{id}
	}
	var peer *serviceBusPeer
	if id != "" {
		peer = &serviceBusPeer{}
	}
	conn, err := openServiceBus(ctx, ctx, nil, peer)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	manager, err := bindUnitManager(ctx, conn)
	if err != nil {
		return nil, err
	}
	batch, _, err := manager.list(ctx, patterns)
	if err != nil {
		return nil, err
	}
	if id == "" {
		batch.GetMetadata().EnumerationComplete = new(true)
	} else {
		records := batch.GetRecords()
		if len(records) == 0 {
			return nil, extension.Status(v1.Code_NOT_FOUND, "systemd unit is not loaded")
		}
		if len(records) != 1 || records[0].GetId() != id {
			return nil, extension.Status(v1.Code_STALE_IDENTITY, "systemd did not resolve the canonical unit name")
		}
		if err = manager.attachDetails(ctx, batch, records[0].GetServiceUnit(), peer.pid); err != nil {
			return nil, err
		}
	}
	if err = manager.verify(ctx); err != nil {
		return nil, err
	}
	return batch, nil
}

func (m *unitManager) list(ctx context.Context, patterns []string) (*v1.Batch, dbus.Sequence, error) {
	start := time.Now()
	var units []unitEntry
	// ListUnitsByNames and LoadUnit may load units. Patterns only enumerate
	// currently loaded canonical units. Exact names contain no glob operators.
	call := m.conn.Object(m.owner, systemdManagerPath).CallWithContext(ctx, unitManagerInterface+".ListUnitsByPatterns",
		dbus.FlagNoAutoStart, []string(nil), patterns)
	if err := call.Store(&units); err != nil {
		return nil, dbus.NoSequence, busError(ctx, err, "list native systemd units")
	}
	if len(units) > maxInventoryUnits {
		return nil, dbus.NoSequence, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"systemd unit inventory exceeds record limit",
		)
	}
	records := make([]*v1.Record, 0, len(units))
	for i := range units {
		entry := &units[i]
		if !validInventoryName(entry.Name) || !validUnit(entry) {
			return nil, dbus.NoSequence, extension.Status(v1.Code_TRANSPORT, "invalid native systemd unit summary")
		}
		unit := &v1.ServiceUnit{
			Name:              entry.Name,
			Manager:           managerSystemd,
			Scope:             "system",
			Kind:              inventoryKind(entry.Name),
			Description:       entry.Description,
			LoadState:         entry.LoadState,
			ActiveState:       entry.ActiveState,
			SubState:          entry.SubState,
			ManagerGeneration: m.generation,
		}
		records = append(records, &v1.Record{Id: entry.Name, Value: &v1.Record_ServiceUnit{ServiceUnit: unit}})
	}
	slices.SortFunc(records, func(a, b *v1.Record) int { return strings.Compare(a.GetId(), b.GetId()) })
	for i := 1; i < len(records); i++ {
		if records[i-1].GetId() == records[i].GetId() {
			return nil, dbus.NoSequence, extension.Status(v1.Code_TRANSPORT, "duplicate native systemd unit identity")
		}
	}
	end := time.Now().UnixNano()
	return &v1.Batch{
		Kind:                    v1.EventKind_SNAPSHOT,
		Records:                 records,
		CollectionStartUnixNano: start.UnixNano(),
		CollectionEndUnixNano:   end,
		Metadata: &v1.Metadata{Source: unitInventorySource, ObservedUnixNano: end, Limitations: []string{
			"Loaded canonical .service and .timer units in the system manager only",
		}},
	}, call.ResponseSequence, nil
}

func inventoryKind(name string) string {
	if prefix, ok := strings.CutSuffix(name, ".service"); ok && prefix != "" {
		return unitKindService
	}
	if prefix, ok := strings.CutSuffix(name, ".timer"); ok && prefix != "" {
		return "timer"
	}
	return ""
}

func validInventoryName(name string) bool {
	if len(name) > servicecontrol.MaxUnitNameBytes || inventoryKind(name) == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') &&
			strings.IndexByte(":-_.\\@", c) < 0 {
			return false
		}
	}
	return true
}

func unitCapabilityFailure(err error) (v1.CapabilityStatus, string) {
	status, _ := errors.AsType[*extension.Error](err)
	code := statusCode(status)
	if code == v1.Code_UNSUPPORTED {
		return v1.CapabilityStatus_UNSUPPORTED_OS, err.Error()
	}
	if code == v1.Code_PERMISSION_DENIED {
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED, err.Error()
	}
	if code == v1.Code_RESOURCE_EXHAUSTED {
		return v1.CapabilityStatus_RESOURCE_LIMIT, err.Error()
	}
	return v1.CapabilityStatus_FAILED, err.Error()
}

func statusCode(status *extension.Error) v1.Code {
	if status == nil {
		return v1.Code_INTERNAL
	}
	return status.Code
}
