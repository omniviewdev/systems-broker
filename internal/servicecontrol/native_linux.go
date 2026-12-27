//go:build linux

package servicecontrol

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/services"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	systemdDestination                 = "org.freedesktop.systemd1"
	managerInterface                   = "org.freedesktop.systemd1.Manager"
	unitInterface                      = "org.freedesktop.systemd1.Unit"
	serviceInterface                   = "org.freedesktop.systemd1.Service"
	propertyGet                        = "org.freedesktop.DBus.Properties.Get"
	busDestination                     = "org.freedesktop.DBus"
	managerPath        dbus.ObjectPath = "/org/freedesktop/systemd1"
	busPath            dbus.ObjectPath = "/org/freedesktop/DBus"
	maxUnitPathBytes                   = 2048
	propertyTimeout                    = 300 * time.Millisecond
)

func (s *Service) nativeHandle(ctx context.Context, operation operation) (*v1.ServiceControlResult, error) {
	signals := &jobSignals{}
	if operation.execute {
		signals = newJobSignals(operation.unit)
	}
	bus, err := connectSystemBus(ctx, signals)
	if err != nil {
		return nil, err
	}
	busID, err := systemBusIdentity(ctx, bus.conn)
	if err == nil {
		err = s.pinBusIdentity(busID)
	}
	if err != nil {
		return nil, errors.Join(err, bus.Close())
	}
	var peer uint32
	if strings.HasSuffix(operation.unit, ".service") {
		peer, _ = services.SystemdBusPeerPID(bus.socket)
	}
	var result *v1.ServiceControlResult
	if operation.execute {
		result, err = s.executeNative(ctx, bus.conn, peer, signals, operation)
	} else {
		var inspection *v1.ServiceControlInspectResult
		inspection, err = s.inspectNative(ctx, bus.conn, peer, operation.unit)
		if err == nil {
			result = &v1.ServiceControlResult{Result: &v1.ServiceControlResult_Inspect{Inspect: inspection}}
		}
	}
	closeErr := bus.Close()
	if err != nil {
		return nil, errors.Join(err, closeErr)
	}
	if closeErr != nil {
		if execution := result.GetExecute(); execution != nil {
			execution.Limitations = append(execution.GetLimitations(), "Owned native bus cleanup reported an error")
		} else {
			return nil, closeErr
		}
	}
	return result, nil
}

func nativeCapability(ctx context.Context) (string, error) {
	bus, err := connectSystemBus(ctx, &jobSignals{})
	if err != nil {
		return "", err
	}
	id, err := systemBusIdentity(ctx, bus.conn)
	if err == nil {
		_, err = managerOwner(ctx, bus.conn)
	}
	return id, errors.Join(err, bus.Close())
}

func systemBusIdentity(ctx context.Context, conn *dbus.Conn) (string, error) {
	var id string
	err := conn.BusObject().CallWithContext(ctx, busDestination+".GetId", dbus.FlagNoAutoStart).Store(&id)
	if err != nil {
		return "", busError(ctx, err, "resolve native system bus lifetime")
	}
	return id, nil
}

func managerOwner(ctx context.Context, conn *dbus.Conn) (string, error) {
	var owner string
	err := conn.BusObject().
		CallWithContext(ctx, busDestination+".GetNameOwner", dbus.FlagNoAutoStart, systemdDestination).
		Store(&owner)
	if err != nil {
		return "", busError(ctx, err, "resolve native manager owner")
	}
	if !validOwner(owner) {
		return "", extension.Status(v1.Code_TRANSPORT, "native manager returned an invalid lifetime identity")
	}
	return owner, nil
}

func verifyOwner(ctx context.Context, conn *dbus.Conn, expected string) error {
	owner, err := managerOwner(ctx, conn)
	if err != nil {
		if status, ok := errors.AsType[*extension.Error](err); ok && status.Code == v1.Code_UNSUPPORTED {
			return extension.Status(v1.Code_STALE_IDENTITY, "native manager lifetime ended")
		}
		return err
	}
	return matchManagerOwner(expected, owner)
}

func matchManagerOwner(expected, actual string) error {
	if actual != expected {
		return staleManager()
	}
	return nil
}

func resolveUnit(ctx context.Context, conn *dbus.Conn, owner, unit string) (dbus.ObjectPath, error) {
	var path dbus.ObjectPath
	// GetUnit resolves only already-loaded units. Never use LoadUnit or manager
	// StartUnit: those interfaces can implicitly load a unit file by name.
	err := conn.Object(owner, managerPath).
		CallWithContext(ctx, managerInterface+".GetUnit", dbus.FlagNoAutoStart, unit).Store(&path)
	if err != nil {
		return "", busError(ctx, err, "resolve loaded native unit")
	}
	if len(path) > maxUnitPathBytes || !path.IsValid() ||
		!strings.HasPrefix(string(path), "/org/freedesktop/systemd1/unit/") {
		return "", extension.Status(v1.Code_TRANSPORT, "native manager returned an invalid unit object")
	}
	if err = verifyUnitID(ctx, conn, owner, path, unit); err != nil {
		return "", err
	}
	return path, nil
}

func verifyUnitID(ctx context.Context, conn *dbus.Conn, owner string, path dbus.ObjectPath, expected string) error {
	value, err := readProperty(ctx, conn, owner, path, unitInterface, "Id")
	if err != nil {
		return err
	}
	id, valid := value.(string)
	if !valid || id != expected {
		return extension.Status(v1.Code_STALE_IDENTITY, "unit does not match its canonical native identity")
	}
	return nil
}

func readProperty(
	ctx context.Context,
	conn *dbus.Conn,
	owner string,
	path dbus.ObjectPath,
	iface, property string,
) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, safeError(err, "read native unit property")
	}
	bounded, cancel := context.WithTimeout(ctx, propertyTimeout)
	defer cancel()
	var value dbus.Variant
	// Get only these explicitly named properties. In particular, never GetAll
	// Service: it also exposes environment and unrelated native configuration.
	err := conn.Object(owner, path).
		CallWithContext(bounded, propertyGet, dbus.FlagNoAutoStart, iface, property).Store(&value)
	if err != nil {
		return nil, busError(bounded, err, "read native unit property")
	}
	return value.Value(), nil
}
