//go:build linux

package linuxsensors

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/procfs"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	sourceName          = "linux:sysfs-hwmon"
	truncatedChip       = "a hwmon chip has more than 256 channels or 4096 attributes"
	maxChips            = 256
	maxAttributes       = 4096
	maxChannelsPerChip  = 256
	maxAttributeBytes   = 64
	maxNameBytes        = 64
	maxLabelBytes       = 64
	maxLimitations      = 16
	maxCollectionTime   = 2 * time.Second
	defaultChipDeadline = time.Second
	milliUnits          = 1000
	microUnits          = 1_000_000
	// minChipReadInterval bounds how often the broker reads a chip whose access sends a
	// device command, a bus transaction or firmware code, whatever the number of
	// watches and their intervals.
	minChipReadInterval = 30 * time.Second
	// absoluteZeroMilli is 0 K in millidegrees Celsius. NVMe reports 0 K for a sensor it
	// does not implement; no real sensor reads at or below it.
	absoluteZeroMilli = -273150
)

// Attribute suffixes of one channel, from Documentation/hwmon/sysfs-interface.rst.
const (
	attrInput = 1 << iota
	attrAverage
	attrLabel
	attrMin
	attrMax
	attrLowCritical
	attrCritical
	attrEmergency
	attrAlarm
	attrMinAlarm
	attrMaxAlarm
	attrLowCriticalAlarm
	attrCriticalAlarm
	attrFault
)

type probe struct {
	class, devices string
	chipDeadline   time.Duration
	gate           chan struct{}
	now            func() time.Time
	// hook runs after each chip read with the chip name. Only internal tests set it.
	hook  func(chip string)
	mu    sync.Mutex
	chips map[string]*chipState
}

// chipState survives collections. busy holds the chip while a worker reads it, even
// after the collection stopped waiting, so a stuck driver gets at most one reader.
// known is the last read's identity and channels, without values; last is the last
// complete read, served again until minChipReadInterval has passed for chips whose
// reads reach hardware.
type chipState struct {
	busy  bool
	known *chipResult
	last  *chipResult
	at    time.Time
}

var _ extension.Probe = (*probe)(nil)

// One probe serves the whole process, so that the read interval of a chip holds for
// every watch and every runtime collector group.
//
//nolint:gochecknoglobals // Process-wide state bounds hardware commands across constructors.
var shared = sync.OnceValue(func() *probe {
	return newProbe("/sys/class/hwmon", "/sys/devices", defaultChipDeadline)
})

// New returns the process-wide reader of /sys/class/hwmon.
func New() extension.Probe { return shared() }

func newProbe(class, devices string, deadline time.Duration) *probe {
	return &probe{
		class: class, devices: devices, chipDeadline: deadline, now: time.Now,
		gate: make(chan struct{}, 1), chips: make(map[string]*chipState),
	}
}

func (p *probe) Descriptor() *v1.Descriptor { return descriptor() }

// Capability lists the hwmon class directory without reading any sensor.
func (p *probe) Capability(ctx context.Context) *v1.Capability {
	c := &v1.Capability{Descriptor_: descriptor(), Source: sourceName, Requirements: []string{"/sys/class/hwmon"}}
	if ctx.Err() != nil {
		c.Status = v1.CapabilityStatus_CAP_NOT_ASSESSED
		return c
	}
	entries, err := os.ReadDir(p.class)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		c.Status, c.Reason = v1.CapabilityStatus_CAP_API_MISSING, "the kernel has no hwmon class"
	case errors.Is(err, fs.ErrPermission):
		c.Status, c.Reason = v1.CapabilityStatus_CAP_PERMISSION_DENIED, "the hwmon class is not readable"
	case err != nil:
		c.Status, c.Reason = v1.CapabilityStatus_FAILED, "the hwmon class could not be listed"
	case len(entries) == 0:
		c.Reason = "no hwmon chip is registered"
	}
	return c
}

func (p *probe) Collect(ctx context.Context, req *v1.Request) (*v1.Batch, error) {
	if op := req.GetOperation(); op == v1.Operation_EXECUTE || op == v1.Operation_HISTORY {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "the sensors probe provides snapshots only")
	}
	ctx, cancel := context.WithTimeout(ctx, maxCollectionTime)
	defer cancel()
	// Collections wait for each other: a later one usually serves cached chips.
	select {
	case p.gate <- struct{}{}:
	case <-ctx.Done():
		return nil, contextError(ctx)
	}
	defer func() { <-p.gate }()
	start := time.Now().UnixNano()
	entries, err := os.ReadDir(p.class)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, extension.Status(v1.Code_NOT_FOUND, "the kernel has no hwmon class")
		}
		if errors.Is(err, fs.ErrPermission) {
			return nil, extension.Status(v1.Code_PERMISSION_DENIED, "the hwmon class is not readable")
		}
		return nil, extension.Status(v1.Code_INTERNAL, "the hwmon class could not be listed")
	}
	identity := procfs.Identity()
	c := &collection{metadata: &v1.Metadata{
		Source: sourceName, ObservedUnixNano: start, EnumerationComplete: new(true),
		HostId: identity.Host, BootId: identity.Boot, Namespace: identity.Namespace,
	}}
	if identity.Host == "" || identity.Boot == "" {
		c.limit("host or boot identity unavailable")
	}
	if len(entries) > maxChips {
		c.gap("hwmon scan reached its 256-chip bound")
		entries = entries[:maxChips]
	}
	results, err := p.readChips(ctx, c, entries)
	if err != nil {
		return nil, err
	}
	b := &v1.Batch{
		Metadata: c.metadata, Kind: v1.EventKind_SNAPSHOT, SourceType: "native-snapshot",
		CollectionStartUnixNano: start, Records: assemble(results),
	}
	if c.metadata.GetPartial() {
		b.SyncState = v1.SyncState_PARTIAL
	}
	b.CollectionEndUnixNano = time.Now().UnixNano()
	return b, nil
}

type collection struct {
	metadata *v1.Metadata
}

func (c *collection) limit(message string) {
	m := c.metadata
	m.Partial = true
	if slices.Contains(m.GetLimitations(), message) {
		return
	}
	if len(m.GetLimitations()) < maxLimitations {
		m.Limitations = append(m.GetLimitations(), message)
	}
}

func (c *collection) gap(message string) {
	c.metadata.EnumerationComplete = new(false)
	c.limit(message)
}

// pending is one chip handed to a worker.
type pending struct {
	path   string
	result chan *chipResult
}

// readChips starts one worker per chip and waits at most the chip deadline for all
// of them together. A chip still reading, or still busy from an earlier collection,
// is reported with its last known channels and no values.
func (p *probe) readChips(ctx context.Context, c *collection, entries []os.DirEntry) ([]*chipResult, error) {
	results := make([]*chipResult, 0, len(entries))
	var waiting []pending
	for _, entry := range entries {
		dir := filepath.Join(p.class, entry.Name())
		path, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue // The chip was unregistered during the scan.
		}
		cached, known, decision := p.claim(path)
		switch decision {
		case claimCached:
			if cached.truncated {
				c.gap(truncatedChip)
			}
			results = append(results, cached)
			continue
		case claimBusy:
			results = append(results, p.unanswered(c, known, v1.SensorReadStatus_SENSOR_READ_STATUS_BUSY))
			continue
		case claimRead:
		}
		result := make(chan *chipResult, 1)
		waiting = append(waiting, pending{path: path, result: result})
		go func() {
			r := readChip(dir, path, p.devices)
			at := p.now()
			r.stamp(at)
			if p.hook != nil {
				p.hook(r.chip)
			}
			p.release(path, r, at)
			result <- r.clone()
		}()
	}
	answers, err := p.await(ctx, waiting)
	if err != nil {
		return nil, err
	}
	for i, r := range answers {
		switch {
		case r == nil:
			results = append(results, p.unanswered(c, p.known(waiting[i].path),
				v1.SensorReadStatus_SENSOR_READ_STATUS_TIMED_OUT))
		case r.err != "":
			c.gap(r.err)
		default:
			if r.truncated {
				c.gap(truncatedChip)
			}
			results = append(results, r)
		}
	}
	return slices.DeleteFunc(results, func(r *chipResult) bool { return r == nil }), nil
}

// await collects the answers that arrive within one chip deadline shared by all
// workers; a nil answer is a chip that is still reading.
func (p *probe) await(ctx context.Context, waiting []pending) ([]*chipResult, error) {
	answers := make([]*chipResult, len(waiting))
	timer := time.NewTimer(p.chipDeadline)
	defer timer.Stop()
	for i, w := range waiting {
		select {
		case answers[i] = <-w.result:
			continue
		case <-ctx.Done():
			return nil, contextError(ctx)
		case <-timer.C:
		}
		// The deadline passed: take only answers that are already there.
		for j := i; j < len(waiting); j++ {
			select {
			case answers[j] = <-waiting[j].result:
			default:
			}
		}
		break
	}
	return answers, nil
}

func contextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "sensor collection deadline exceeded")
	}
	return extension.Status(v1.Code_CANCELLED, "sensor collection cancelled")
}

type claim int

const (
	claimRead claim = iota
	claimCached
	claimBusy
)

// claim serves a recent read of a chip that reaches hardware, reports a chip whose
// earlier read has not returned, or marks the chip busy for a new read.
func (p *probe) claim(path string) (*chipResult, *chipResult, claim) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := p.chips[path]
	if state == nil {
		if len(p.chips) >= maxChips {
			for key, old := range p.chips {
				if !old.busy {
					delete(p.chips, key)
				}
			}
		}
		state = &chipState{}
		p.chips[path] = state
	}
	if state.busy {
		return nil, state.known, claimBusy
	}
	if state.last != nil && state.last.budgeted() && p.now().Sub(state.at) < minChipReadInterval {
		return state.last.clone(), nil, claimCached
	}
	state.busy = true
	return nil, nil, claimRead
}

// release keeps r; collections receive clones, because assemble edits its sensors.
func (p *probe) release(path string, r *chipResult, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := p.chips[path]
	if state == nil {
		return
	}
	state.busy = false
	if r.err == "" {
		state.known, state.last, state.at = r.skeleton(), r, at
	}
}

func (p *probe) known(path string) *chipResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	if state := p.chips[path]; state != nil {
		return state.known
	}
	return nil
}

// unanswered reports a chip that gave no answer in this collection. Without an earlier
// read its channels are unknown, so the scan is incomplete rather than empty.
func (p *probe) unanswered(c *collection, known *chipResult, status v1.SensorReadStatus) *chipResult {
	if status == v1.SensorReadStatus_SENSOR_READ_STATUS_BUSY {
		c.limit("a hwmon chip is still answering an earlier read")
	} else {
		c.limit("a hwmon chip did not answer within its time bound")
	}
	if known == nil {
		c.gap("the channels of an unanswered hwmon chip are unknown")
		return nil
	}
	out := known.skeleton()
	for _, s := range out.sensors {
		s.Status = status
	}
	return out
}

// chipResult is one chip's identity and channels.
type chipResult struct {
	chip       string // hwmon name
	path       string // real sysfs path of the hwmon directory; orders duplicates
	identity   string // chip@device, before disambiguation
	sensors    []*v1.Sensor
	truncated  bool
	err        string
	persistent bool
}

// budgeted reports a chip whose reads reach hardware outside the processor.
func (r *chipResult) budgeted() bool {
	return len(r.sensors) == 0 || r.sensors[0].GetAccess() != v1.SensorAccess_SENSOR_ACCESS_CPU
}

func (r *chipResult) stamp(at time.Time) {
	for _, s := range r.sensors {
		s.ReadUnixNano = new(at.UnixNano())
	}
}

func (r *chipResult) clone() *chipResult {
	out := *r
	out.sensors = make([]*v1.Sensor, len(r.sensors))
	for i, s := range r.sensors {
		out.sensors[i] = proto.CloneOf(s)
	}
	return &out
}

func (r *chipResult) skeleton() *chipResult {
	out := &chipResult{chip: r.chip, path: r.path, identity: r.identity, persistent: r.persistent}
	out.sensors = make([]*v1.Sensor, len(r.sensors))
	for i, s := range r.sensors {
		out.sensors[i] = &v1.Sensor{
			Chip: s.GetChip(), DevicePath: s.GetDevicePath(), PersistentIdentity: s.GetPersistentIdentity(),
			Kind: s.GetKind(), Channel: s.GetChannel(), Label: s.Label, Access: s.GetAccess(),
		}
	}
	return out
}

// assemble names the records. Two chips with the same name and device get an ordinal
// in path order, and lose persistent identity.
func assemble(results []*chipResult) []*v1.Record {
	slices.SortFunc(results, func(a, b *chipResult) int {
		return cmp.Or(strings.Compare(a.identity, b.identity), strings.Compare(a.path, b.path))
	})
	var records []*v1.Record
	for i, r := range results {
		identity := r.identity
		ordinal := 1
		for j := i - 1; j >= 0 && results[j].identity == r.identity; j-- {
			ordinal++
		}
		duplicate := ordinal > 1 || i+1 < len(results) && results[i+1].identity == r.identity
		if ordinal > 1 {
			identity += "#" + strconv.Itoa(ordinal)
		}
		for _, s := range r.sensors {
			if duplicate {
				s.PersistentIdentity = false
			}
			records = append(records, &v1.Record{
				Id: RecordPrefix + identity + "/" + kindPrefix(
					s.GetKind(),
				) + strconv.FormatUint(
					uint64(s.GetChannel()),
					10,
				),
				Value: &v1.Record_Sensor{Sensor: s},
			})
		}
	}
	slices.SortFunc(records, func(a, b *v1.Record) int { return strings.Compare(a.GetId(), b.GetId()) })
	return records
}

func kindPrefix(kind v1.SensorKind) string {
	switch kind {
	case v1.SensorKind_SENSOR_KIND_TEMPERATURE:
		return "temp"
	case v1.SensorKind_SENSOR_KIND_FAN:
		return "fan"
	case v1.SensorKind_SENSOR_KIND_VOLTAGE:
		return "in"
	case v1.SensorKind_SENSOR_KIND_POWER:
		return "power"
	case v1.SensorKind_SENSOR_KIND_CURRENT:
		return "curr"
	case v1.SensorKind_SENSOR_KIND_UNSPECIFIED:
	}
	return "unknown"
}

// readChip runs in a worker; every read below may block in the driver.
func readChip(dir, path, devices string) *chipResult {
	r := &chipResult{path: path}
	attributes := dir
	if _, err := os.Lstat(filepath.Join(dir, "name")); err != nil {
		attributes = filepath.Join(dir, "device") // Drivers registered before the hwmon API rework.
	}
	name, ok := readText(filepath.Join(attributes, "name"), maxNameBytes)
	if !ok || strings.IndexFunc(name, func(c rune) bool { return c <= ' ' || c > '~' }) >= 0 {
		r.err = "a hwmon chip has no valid name"
		return r
	}
	device, bus, persistent := devicePath(dir, devices)
	r.chip, r.identity, r.persistent = name, name+"@"+device, persistent
	access := classify(name, bus)
	channels, truncated := listChannels(attributes)
	r.truncated = truncated
	for _, ch := range channels {
		s := &v1.Sensor{
			Chip: name, DevicePath: device, PersistentIdentity: persistent,
			Kind: ch.kind, Channel: ch.channel, Access: access,
		}
		readChannel(s, filepath.Join(attributes, ch.prefix), ch.present, name == "drivetemp")
		r.sensors = append(r.sensors, s)
	}
	return r
}

// devicePath returns the chip's device path below the devices root, cut at the nearest
// ancestor on a bus (PCI, platform, I2C, ACPI...). Class devices such as nvme0 are
// numbered in probe order and are not stable across reboots; their bus parent is.
func devicePath(dir, devices string) (string, string, bool) {
	target, err := filepath.EvalSymlinks(filepath.Join(dir, "device"))
	if err != nil {
		return "", "", false
	}
	prefix := devices + string(filepath.Separator)
	if !strings.HasPrefix(target, prefix) {
		return "", "", false
	}
	for at := target; strings.HasPrefix(at, prefix); at = filepath.Dir(at) {
		subsystem, subsystemErr := filepath.EvalSymlinks(filepath.Join(at, "subsystem"))
		if subsystemErr == nil && filepath.Base(filepath.Dir(subsystem)) == "bus" {
			path := strings.TrimPrefix(at, prefix)
			return path, filepath.Base(subsystem), !probeOrdered(path)
		}
	}
	return strings.TrimPrefix(target, prefix), "", false
}

// probeOrdered reports a path with a component the kernel numbers in probe order:
// I2C adapters, SCSI hosts, libata ports and USB buses.
func probeOrdered(path string) bool {
	for component := range strings.SplitSeq(path, "/") {
		for _, prefix := range [...]string{"i2c-", "host", "ata", "usb"} {
			digits, ok := strings.CutPrefix(component, prefix)
			if ok && digits != "" && strings.Trim(digits, "0123456789") == "" {
				return true
			}
		}
	}
	return false
}

// classify names the cost of a value read from the driver and its bus.
func classify(chip, bus string) v1.SensorAccess {
	switch chip {
	case "coretemp", "k10temp", "k8temp", "zenpower", "x86_pkg_temp", "fam15h_power", "via_cputemp":
		return v1.SensorAccess_SENSOR_ACCESS_CPU
	case "nvme", "drivetemp", "amdgpu", "radeon", "nouveau":
		return v1.SensorAccess_SENSOR_ACCESS_DEVICE_COMMAND
	case "acpitz", "power_meter", "dell_smm", "hp_wmi_sensors", "asus_wmi_sensors":
		return v1.SensorAccess_SENSOR_ACCESS_FIRMWARE
	}
	switch bus {
	case "i2c", "isa", "spi":
		return v1.SensorAccess_SENSOR_ACCESS_BUS
	case "acpi":
		return v1.SensorAccess_SENSOR_ACCESS_FIRMWARE
	}
	for _, prefix := range [...]string{"nct", "it8", "w83", "f71", "f75", "sch5", "smsc47", "asus_ec"} {
		if strings.HasPrefix(chip, prefix) {
			return v1.SensorAccess_SENSOR_ACCESS_BUS
		}
	}
	return v1.SensorAccess_SENSOR_ACCESS_UNSPECIFIED
}

type channel struct {
	prefix  string // "temp1"
	kind    v1.SensorKind
	channel uint32
	present int
}

// listChannels groups the attribute files of one chip by channel.
func listChannels(dir string) ([]channel, bool) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	names, err := f.Readdirnames(maxAttributes + 1)
	truncated := len(names) > maxAttributes || err != nil && !errors.Is(err, io.EOF)
	if len(names) > maxAttributes {
		names = names[:maxAttributes]
	}
	byPrefix := make(map[string]*channel)
	for _, name := range names {
		prefix, suffix, ok := strings.Cut(name, "_")
		if !ok {
			continue
		}
		kind, number, ok := parseChannel(prefix)
		bit := suffixBit(suffix)
		if !ok || bit == 0 {
			continue
		}
		ch := byPrefix[prefix]
		if ch == nil {
			if len(byPrefix) == maxChannelsPerChip {
				truncated = true
				continue
			}
			ch = &channel{prefix: prefix, kind: kind, channel: number}
			byPrefix[prefix] = ch
		}
		ch.present |= bit
	}
	out := make([]channel, 0, len(byPrefix))
	for _, ch := range byPrefix {
		out = append(out, *ch)
	}
	slices.SortFunc(out, func(a, b channel) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.channel, b.channel))
	})
	return out, truncated
}

func parseChannel(prefix string) (v1.SensorKind, uint32, bool) {
	for _, k := range [...]struct {
		name string
		kind v1.SensorKind
	}{
		{"temp", v1.SensorKind_SENSOR_KIND_TEMPERATURE}, {"fan", v1.SensorKind_SENSOR_KIND_FAN},
		{"in", v1.SensorKind_SENSOR_KIND_VOLTAGE}, {"power", v1.SensorKind_SENSOR_KIND_POWER},
		{"curr", v1.SensorKind_SENSOR_KIND_CURRENT},
	} {
		digits, ok := strings.CutPrefix(prefix, k.name)
		if !ok || digits == "" || digits[0] < '0' || digits[0] > '9' {
			continue
		}
		n, err := strconv.ParseUint(digits, 10, 16)
		if err != nil {
			return 0, 0, false
		}
		return k.kind, uint32(n), true
	}
	return 0, 0, false
}

func suffixBit(suffix string) int {
	switch suffix {
	case "input":
		return attrInput
	case "average":
		return attrAverage
	case "label":
		return attrLabel
	case "min":
		return attrMin
	case "max":
		return attrMax
	case "lcrit":
		return attrLowCritical
	case "crit":
		return attrCritical
	case "emergency":
		return attrEmergency
	case "alarm":
		return attrAlarm
	case "min_alarm":
		return attrMinAlarm
	case "max_alarm":
		return attrMaxAlarm
	case "lcrit_alarm":
		return attrLowCriticalAlarm
	case "crit_alarm":
		return attrCriticalAlarm
	case "fault":
		return attrFault
	default:
		return 0
	}
}

// readChannel fills one sensor. For drivetemp only the limits are read: the driver
// keeps them in memory, while its value read sends ATA SMART commands (a timeout of
// 1 s up to Linux 6.12 and 10 s from 6.13, five retries each) and spins up a disk in
// standby.
func readChannel(s *v1.Sensor, prefix string, present int, wakesDevice bool) {
	scale := scaleOf(s.GetKind())
	if present&attrLabel != 0 {
		if label, ok := readText(prefix+"_label", maxLabelBytes); ok && utf8.ValidString(label) &&
			strings.IndexFunc(label, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
			s.Label = &label
		}
	}
	input := prefix + "_input"
	if present&attrInput == 0 && present&attrAverage != 0 && s.GetKind() == v1.SensorKind_SENSOR_KIND_POWER {
		input, present = prefix+"_average", present|attrInput
	}
	switch {
	case present&attrInput == 0:
		s.Status = v1.SensorReadStatus_SENSOR_READ_STATUS_NO_VALUE
	case wakesDevice:
		s.Status = v1.SensorReadStatus_SENSOR_READ_STATUS_NOT_READ_WAKES_DEVICE
	default:
		readValue(s, input, scale)
	}
	for _, limit := range [...]struct {
		bit int
		out **float64
	}{
		{attrMin, &s.Minimum}, {attrMax, &s.Maximum}, {attrLowCritical, &s.CriticalLow},
		{attrCritical, &s.Critical}, {attrEmergency, &s.Emergency},
	} {
		if present&limit.bit == 0 {
			continue
		}
		if value, status := readInteger(
			prefix + "_" + suffixName(limit.bit),
		); status == v1.SensorReadStatus_SENSOR_READ_STATUS_OK {
			*limit.out = new(float64(value) / scale)
		}
	}
	if wakesDevice {
		return
	}
	for _, flag := range [...]struct {
		bit int
		out **bool
	}{
		{attrAlarm, &s.Alarm}, {attrMinAlarm, &s.MinimumAlarm}, {attrMaxAlarm, &s.MaximumAlarm},
		{attrLowCriticalAlarm, &s.CriticalLowAlarm}, {attrCriticalAlarm, &s.CriticalAlarm}, {attrFault, &s.Fault},
	} {
		if present&flag.bit == 0 {
			continue
		}
		if value, status := readInteger(
			prefix + "_" + suffixName(flag.bit),
		); status == v1.SensorReadStatus_SENSOR_READ_STATUS_OK {
			*flag.out = new(value != 0)
		}
	}
}

// readValue reads the channel value. A temperature at or below 0 K is not a reading.
func readValue(s *v1.Sensor, path string, scale float64) {
	value, status := readInteger(path)
	if status == v1.SensorReadStatus_SENSOR_READ_STATUS_OK && s.GetKind() == v1.SensorKind_SENSOR_KIND_TEMPERATURE &&
		value <= absoluteZeroMilli {
		status = v1.SensorReadStatus_SENSOR_READ_STATUS_UNAVAILABLE
	}
	s.Status = status
	if status == v1.SensorReadStatus_SENSOR_READ_STATUS_OK {
		s.Value = new(float64(value) / scale)
	}
}

func suffixName(bit int) string {
	switch bit {
	case attrMin:
		return "min"
	case attrMax:
		return "max"
	case attrLowCritical:
		return "lcrit"
	case attrCritical:
		return "crit"
	case attrEmergency:
		return "emergency"
	case attrAlarm:
		return "alarm"
	case attrMinAlarm:
		return "min_alarm"
	case attrMaxAlarm:
		return "max_alarm"
	case attrLowCriticalAlarm:
		return "lcrit_alarm"
	case attrCriticalAlarm:
		return "crit_alarm"
	default:
		return "fault"
	}
}

// scaleOf converts sysfs units (millidegrees, millivolts, milliamperes, microwatts,
// RPM) to the unit of the kind.
func scaleOf(kind v1.SensorKind) float64 {
	switch kind {
	case v1.SensorKind_SENSOR_KIND_POWER:
		return microUnits
	case v1.SensorKind_SENSOR_KIND_FAN:
		return 1
	case v1.SensorKind_SENSOR_KIND_TEMPERATURE, v1.SensorKind_SENSOR_KIND_VOLTAGE,
		v1.SensorKind_SENSOR_KIND_CURRENT, v1.SensorKind_SENSOR_KIND_UNSPECIFIED:
	}
	return milliUnits
}

func readInteger(path string) (int64, v1.SensorReadStatus) {
	raw, err := readBounded(path, maxAttributeBytes)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return 0, v1.SensorReadStatus_SENSOR_READ_STATUS_PERMISSION_DENIED
		}
		return 0, v1.SensorReadStatus_SENSOR_READ_STATUS_UNAVAILABLE
	}
	n, err := strconv.ParseInt(string(bytes.TrimSpace(raw)), 10, 64)
	if err != nil {
		return 0, v1.SensorReadStatus_SENSOR_READ_STATUS_MALFORMED
	}
	return n, v1.SensorReadStatus_SENSOR_READ_STATUS_OK
}

func readText(path string, limit int) (string, bool) {
	raw, err := readBounded(path, limit)
	if err != nil {
		return "", false
	}
	text := string(bytes.TrimSpace(raw))
	return text, text != ""
}

func readBounded(path string, limit int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, errors.New("attribute exceeds its bound")
	}
	return raw, nil
}
