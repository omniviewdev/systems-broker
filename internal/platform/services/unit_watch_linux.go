//go:build linux

package services

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

// Argument counts of the systemd manager and D-Bus property signals, and hex digit values.
const (
	unitNewRemovedArgs    = 2
	jobRemovedArgs        = 4
	propertiesChangedArgs = 3
	hexNibbleBits         = 4
	hexLetterBase         = 10
)

const (
	unitSignalQueue   = 256
	unitChangeBatch   = 64
	unitCoalesceDelay = 30 * time.Millisecond
	ownerSignal       = busInterface + ".NameOwnerChanged"
	propertySignal    = busInterface + ".Properties.PropertiesChanged"
)

type unitInvalidation struct {
	name     string
	sequence dbus.Sequence
}

// DeliverSignal runs on godbus's reader. Its queue stores only bounded names,
// not native property payloads, and never spawns an overflow goroutine.
type unitSignals struct {
	ctx    context.Context
	owner  atomic.Value // string
	queue  chan unitInvalidation
	lost   chan struct{}
	status atomic.Pointer[extension.Error]
}

func (s *unitSignals) fail(code v1.Code, reason string) {
	if s.ctx.Err() != nil {
		return
	}
	failure := &extension.Error{Code: code, Message: reason}
	if s.status.CompareAndSwap(nil, failure) {
		close(s.lost)
		// Also abort a blocked response so an overrun cannot leave a stale
		// authoritative cut draining while the caller waits for the gap.
		extension.AbortResponse(s.ctx, failure)
	}
}

func (s *unitSignals) err() error {
	if err := s.status.Load(); err != nil {
		return err
	}
	return s.ctx.Err()
}

func (s *unitSignals) DeliverSignal(_, _ string, signal *dbus.Signal) {
	if signal.Name == ownerSignal && signal.Sender == busInterface && signal.Path == busObjectPath {
		s.fail(v1.Code_RESYNC_REQUIRED, "systemd manager ownership changed; request a fresh cut")
		return
	}
	owner, _ := s.owner.Load().(string)
	if owner == "" || signal.Sender != owner {
		return
	}
	var name string
	switch signal.Name {
	case unitManagerInterface + ".Reloading":
		s.fail(v1.Code_RESYNC_REQUIRED, "systemd manager reloaded; request a fresh cut")
		return
	case unitManagerInterface + ".UnitNew", unitManagerInterface + ".UnitRemoved":
		if len(signal.Body) != unitNewRemovedArgs {
			s.malformed()
			return
		}
		name, _ = signal.Body[0].(string)
	case unitManagerInterface + ".JobRemoved":
		if len(signal.Body) != jobRemovedArgs {
			s.malformed()
			return
		}
		name, _ = signal.Body[2].(string)
	case propertySignal:
		name = inventoryNameFromPath(signal.Path)
		if name == "" {
			return
		}
		relevant, valid := relevantUnitProperties(signal.Body)
		if !valid {
			s.malformed()
		}
		if !relevant {
			return
		}
	default:
		return
	}
	if name == "" || signal.Sequence == dbus.NoSequence {
		s.malformed()
		return
	}
	if inventoryKind(name) == "" {
		return
	}
	if !validInventoryName(name) {
		s.malformed()
		return
	}
	select {
	case s.queue <- unitInvalidation{name: name, sequence: signal.Sequence}:
	default:
		s.fail(v1.Code_DATA_GAP, "native systemd signal queue overflowed; request a fresh cut")
	}
}

func (s *unitSignals) malformed() {
	s.fail(v1.Code_DATA_GAP, "invalid native systemd signal; request a fresh cut")
}

func relevantUnitProperties(body []any) (bool, bool) {
	if len(body) != propertiesChangedArgs {
		return false, false
	}
	iface, ifaceOK := body[0].(string)
	changed, changedOK := body[1].(map[string]dbus.Variant)
	invalidated, invalidatedOK := body[2].([]string)
	if !ifaceOK || !changedOK || !invalidatedOK {
		return false, false
	}
	for name := range changed {
		if observedUnitProperty(iface, name) {
			return true, true
		}
	}
	for _, name := range invalidated {
		if observedUnitProperty(iface, name) {
			return true, true
		}
	}
	return false, true
}

func observedUnitProperty(iface, name string) bool {
	switch iface {
	case unitInterface:
		switch name {
		case "Description",
			"LoadState",
			"ActiveState",
			"SubState",
			propertyRequires,
			"Wants",
			"Triggers",
			"InvocationID":
			return true
		}
	case serviceInterface:
		switch name {
		case "MainPID", "Result", "ExecMainCode", "ExecMainStatus":
			return true
		}
	case timerInterface:
		switch name {
		case "Result", "LastTriggerUSec", "NextElapseUSecRealtime", "NextElapseUSecMonotonic":
			return true
		}
	}
	return false
}

func inventoryNameFromPath(path dbus.ObjectPath) string {
	encoded, ok := strings.CutPrefix(string(path), unitObjectPrefix)
	if !ok || len(encoded) > 3*servicecontrol.MaxUnitNameBytes ||
		(!strings.HasSuffix(encoded, "_2eservice") && !strings.HasSuffix(encoded, "_2etimer")) {
		return ""
	}
	// systemd escapes unit path components with lowercase _hh bytes.
	var decoded strings.Builder
	decoded.Grow(len(encoded))
	for i := 0; i < len(encoded); i++ {
		c := encoded[i]
		if c == '_' {
			if i+2 >= len(encoded) {
				return ""
			}
			high, highOK := unitHexDigit(encoded[i+1])
			low, lowOK := unitHexDigit(encoded[i+2])
			if !highOK || !lowOK {
				return ""
			}
			c = high<<hexNibbleBits | low
			i += 2
		}
		decoded.WriteByte(c)
	}
	return decoded.String()
}

func unitHexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + hexLetterBase, true
	default:
		return 0, false
	}
}

func subscribeUnitManager(ctx context.Context, conn *dbus.Conn, signals *unitSignals) (*unitManager, error) {
	if err := conn.AddMatchSignalContext(
		ctx,
		dbus.WithMatchSender(
			busInterface,
		),
		dbus.WithMatchObjectPath(busObjectPath),
		dbus.WithMatchInterface(busInterface),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, systemdDestination),
	); err != nil {
		return nil, busError(ctx, err, "subscribe systemd manager lifetime")
	}
	manager, err := bindUnitManager(ctx, conn)
	if err != nil {
		return nil, err
	}
	signals.owner.Store(manager.owner)
	if err = conn.AddMatchSignalContext(ctx, dbus.WithMatchSender(manager.owner),
		dbus.WithMatchObjectPath(systemdManagerPath), dbus.WithMatchInterface(unitManagerInterface)); err != nil {
		return nil, busError(ctx, err, "subscribe systemd manager changes")
	}
	if err = conn.AddMatchSignalContext(
		ctx,
		dbus.WithMatchSender(manager.owner),
		dbus.WithMatchPathNamespace(unitObjectTree),
		dbus.WithMatchInterface(busInterface+".Properties"),
		dbus.WithMatchMember("PropertiesChanged"),
	); err != nil {
		return nil, busError(ctx, err, "subscribe systemd unit properties")
	}
	// The private connection owns the match rules and systemd subscription.
	// Subscribe is a status operation, not service control or policy elevation.
	if err = conn.Object(manager.owner, systemdManagerPath).
		CallWithContext(ctx, unitManagerInterface+".Subscribe", dbus.FlagNoAutoStart).Err; err != nil {
		return nil, busError(ctx, err, "enable native systemd unit changes")
	}
	return manager, nil
}

func (*unitInventory) WatchInventory(ctx context.Context, emit func(*v1.Batch) error) error {
	setup, cancel := context.WithTimeout(ctx, collectionTimeout)
	defer cancel()
	signals := &unitSignals{ctx: ctx, queue: make(chan unitInvalidation, unitSignalQueue), lost: make(chan struct{})}
	conn, err := openServiceBus(ctx, setup, signals, nil)
	if err != nil {
		return err
	}
	defer conn.Close()
	manager, err := subscribeUnitManager(setup, conn, signals)
	if err != nil {
		if loss := signals.err(); loss != nil {
			return loss
		}
		return err
	}
	stop := context.AfterFunc(conn.Context(), func() {
		signals.fail(v1.Code_DATA_GAP, "system bus disconnected; request a fresh cut")
	})
	defer stop()
	batch, cut, err := manager.list(setup, inventoryPatterns())
	if err == nil {
		err = manager.verify(setup)
	}
	if loss := signals.err(); loss != nil {
		return loss
	}
	if err != nil {
		return err
	}
	cancel()
	members := make(map[string]struct{}, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		members[record.GetId()] = struct{}{}
	}
	// One manager list response is the committed membership cut. The reader
	// delivers preceding manager signals before exposing its response sequence.
	// Later signals stay queued and are resolved by another native read. This
	// is a convergent view, not a transcript of every transient unit state.
	batch.GetMetadata().EnumerationComplete = new(true)
	if err = emit(batch); err != nil {
		return err
	}
	return manager.watchChanges(ctx, signals, cut, members, emit)
}

func (m *unitManager) watchChanges(
	ctx context.Context,
	signals *unitSignals,
	cut dbus.Sequence,
	members map[string]struct{},
	emit func(*v1.Batch) error,
) error {
	var revision uint64
	dirty := make(map[string]struct{}, unitChangeBatch)
	timer := time.NewTimer(unitCoalesceDelay)
	timer.Stop()
	defer timer.Stop()
	for {
		if err := signals.err(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return signals.err()
		case <-signals.lost:
			return signals.err()
		case change := <-signals.queue:
			if change.sequence <= cut {
				continue
			}
			if len(dirty) == 0 {
				timer.Reset(unitCoalesceDelay)
			}
			dirty[change.name] = struct{}{}
			if len(dirty) < unitChangeBatch {
				continue
			}
			timer.Stop()
		case <-timer.C:
		}
		revision++
		if err := m.refreshChanges(ctx, signals, members, dirty, revision, emit); err != nil {
			return err
		}
		clear(dirty)
	}
}

func (m *unitManager) refreshChanges(
	ctx context.Context,
	signals *unitSignals,
	members, dirty map[string]struct{},
	revision uint64,
	emit func(*v1.Batch) error,
) error {
	var names [unitChangeBatch]string
	patterns := names[:0]
	for name := range dirty {
		patterns = append(patterns, name)
	}
	bounded, cancel := context.WithTimeout(ctx, collectionTimeout)
	batch, _, err := m.list(bounded, patterns)
	cancel()
	if loss := signals.err(); loss != nil {
		return loss
	}
	if err != nil {
		return extension.Status(
			v1.Code_DATA_GAP,
			"native systemd invalidations could not be reconciled; request a fresh cut",
		)
	}
	creates, updates, deletes, err := classifyUnitChanges(batch, members, dirty, revision)
	if err != nil {
		return err
	}
	if len(members)+len(creates)-len(deletes) > maxInventoryUnits {
		return extension.Status(v1.Code_DATA_GAP, "native systemd inventory exceeded its live record limit")
	}
	for _, record := range creates {
		members[record.GetId()] = struct{}{}
	}
	for _, record := range deletes {
		delete(members, record.GetId())
	}
	slices.SortFunc(deletes, func(a, b *v1.Record) int { return strings.Compare(a.GetId(), b.GetId()) })
	return emitUnitChanges(signals, emit, batch, deletes, creates, updates)
}

// classifyUnitChanges sorts the refreshed records of the requested units into
// creations and updates, and the requested units that are gone into deletions.
// It removes each answered unit from dirty.
func classifyUnitChanges(
	batch *v1.Batch, members, dirty map[string]struct{}, revision uint64,
) ([]*v1.Record, []*v1.Record, []*v1.Record, error) {
	var creates, updates, deletes []*v1.Record
	for _, record := range batch.GetRecords() {
		id := record.GetId()
		if _, requested := dirty[id]; !requested {
			return nil, nil, nil, extension.Status(v1.Code_DATA_GAP, "native systemd change did not match its identity")
		}
		delete(dirty, id)
		record.GetServiceUnit().Revision = revision
		if _, exists := members[id]; exists {
			updates = append(updates, record)
		} else {
			creates = append(creates, record)
		}
	}
	for id := range dirty {
		if _, exists := members[id]; exists {
			deletes = append(deletes, &v1.Record{Id: id})
		}
	}
	return creates, updates, deletes, nil
}

// emitUnitChanges emits deletions, then creations, then updates, each as one batch.
func emitUnitChanges(
	signals *unitSignals, emit func(*v1.Batch) error, batch *v1.Batch, deletes, creates, updates []*v1.Record,
) error {
	for _, changes := range []struct {
		kind    v1.EventKind
		records []*v1.Record
	}{{v1.EventKind_DELETE, deletes}, {v1.EventKind_CREATE, creates}, {v1.EventKind_UPDATE, updates}} {
		if len(changes.records) == 0 {
			continue
		}
		if err := signals.err(); err != nil {
			return err
		}
		if err := emit(&v1.Batch{
			Kind:                    changes.kind,
			Records:                 changes.records,
			Metadata:                batch.GetMetadata(),
			CollectionStartUnixNano: batch.GetCollectionStartUnixNano(),
			CollectionEndUnixNano:   batch.GetCollectionEndUnixNano(),
		}); err != nil {
			return err
		}
	}
	return nil
}
