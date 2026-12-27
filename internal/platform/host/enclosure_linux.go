//go:build linux

package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/ses"
)

const (
	linuxEnclosureType  = "13" // SCSI peripheral type of an enclosure services device
	linuxMaxProcessors  = 64
	linuxSESWorkers     = 4
	linuxSharedDriveMin = 2
	// linuxSESPages is the command budget of one processor read: pages 1, 2, 7 and 10.
	linuxSESPages = 4
)

// sesReader issues allowlisted RECEIVE DIAGNOSTIC RESULTS commands to one processor.
type sesReader interface {
	ReceiveDiagnostic(page ses.Page, buf []byte) (int, error)
	Close() error
}

// sesOpener opens the SCSI generic node of one enclosure processor.
type sesOpener interface {
	Open(path string, rdev uint64) (sesReader, error)
}

type nativeSES struct{}

func (nativeSES) Open(path string, rdev uint64) (sesReader, error) {
	device, err := ses.Open(path, rdev)
	if err != nil {
		return nil, err
	}
	return device, nil
}

// processorGate allows one outstanding request per enclosure processor in
// this broker process. A command that outlives its collection keeps its
// processor busy until the kernel returns, so repeated requests cannot stack
// commands on one device. A processor whose command timed out or failed in
// transport (the kernel or HBA aborted or reset it) is never queried again by
// this broker process. It is recognised by its SAS address, which survives a
// reset or re-registration, and also by its SCSI generic device number and
// SCSI address. Another broker process, for example a second session or
// another host, keeps its own record and may still query the processor.
type processorGate struct {
	busy   map[uint64]bool
	failed map[string]bool
	mu     sync.Mutex
}

func newProcessorGate() *processorGate {
	return &processorGate{busy: map[uint64]bool{}, failed: map[string]bool{}}
}

// processorKeys names one processor for the refusal record.
func processorKeys(p *linuxProcessor) []string {
	keys := []string{"dev:" + strconv.FormatUint(p.genericDev, 10), "scsi:" + p.proc.GetScsiAddress()}
	if p.sasAddress != nil {
		keys = append(keys, "sas:"+strconv.FormatUint(*p.sasAddress, 16))
	}
	return keys
}

func (g *processorGate) acquire(dev uint64, keys []string) v1.EnclosureRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case slices.ContainsFunc(keys, func(key string) bool { return g.failed[key] }):
		return v1.EnclosureRead_ENCLOSURE_READ_DEFERRED
	case g.busy[dev]:
		return v1.EnclosureRead_ENCLOSURE_READ_BUSY
	}
	g.busy[dev] = true
	return v1.EnclosureRead_ENCLOSURE_READ_UNSPECIFIED
}

func (g *processorGate) release(dev uint64, keys []string, failed bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.busy, dev)
	if failed {
		for _, key := range keys {
			g.failed[key] = true
		}
	}
}

// knownRiskProcessor reports enclosure modules that are reported to stall on
// RECEIVE DIAGNOSTIC RESULTS and then reset, dropping their disks: the NetApp
// IOM3, IOM6 and IOM12 family (for example "DS424IOM6") and the same modules
// sold as IBM N series shelves (EXN3000, EXN3500 and similar). A processor
// whose vendor or model cannot be read is refused too: it cannot be cleared.
// They are never queried, even with the enclosure query grant.
func knownRiskProcessor(vendor, product *string) bool {
	if vendor == nil || product == nil || strings.TrimSpace(*vendor) == "" || strings.TrimSpace(*product) == "" {
		return true
	}
	v, model := strings.ToUpper(strings.TrimSpace(*vendor)), strings.ToUpper(strings.TrimSpace(*product))
	return v == "NETAPP" && strings.Contains(model, "IOM") || v == "IBM" && strings.HasPrefix(model, "EXN")
}

// slotNumberCache keeps the element-to-slot numbering of each processor's
// last decoded page 10. Numbering is configuration, so it is reused only
// while the processor reports the same logical identifier, generation code
// and element layout. It never supplies addresses: those are device state.
type slotNumberCache struct {
	entries map[uint64]slotNumbering
	mu      sync.Mutex
}

type slotNumbering struct {
	numbers    map[uint32]uint32
	layout     string
	id         uint64
	generation uint32
}

// apply records a decoded page 10, or fills a read without one from the
// cache, and reports whether cached slot numbers were used. An ambiguous page
// 10 drops the cache: the configuration no longer proves a mapping.
func (c *slotNumberCache) apply(dev uint64, config *ses.Configuration, status *ses.Status, r *sesResult) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := slotNumbering{layout: config.Layout(), id: config.LogicalID, generation: config.Generation}
	switch {
	case r.additional:
		key.numbers = map[uint32]uint32{}
		for _, slot := range status.Slots {
			if slot.HasSlotNumber {
				key.numbers[slot.ElementIndex] = slot.SlotNumber
			}
		}
		c.entries[dev] = key
		return false
	case r.ambiguous:
		delete(c.entries, dev)
		return false
	}
	cached, ok := c.entries[dev]
	if !ok || cached.layout != key.layout || cached.id != key.id || cached.generation != key.generation {
		return false
	}
	for i := range status.Slots {
		if number, known := cached.numbers[status.Slots[i].ElementIndex]; known {
			status.Slots[i].SlotNumber, status.Slots[i].HasSlotNumber = number, true
		}
	}
	return len(cached.numbers) != 0
}

// retain drops numbering of processors that no longer exist.
func (c *slotNumberCache) retain(devs map[uint64]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for dev := range c.entries {
		if !devs[dev] {
			delete(c.entries, dev)
		}
	}
}

// linuxComponent is one kernel enclosure component: its slot attribute and
// the device the kernel linked to it.
type linuxComponent struct {
	device string
	slot   uint32
}

// linuxProcessor is one enclosure services process before merging.
type linuxProcessor struct {
	proc       *v1.EnclosureProcessor
	vendor     *string
	product    *string
	revision   *string
	config     *ses.Configuration
	status     *ses.Status
	dir        string
	generic    string
	components []linuxComponent
	sasAddress *uint64 // the processor's own SAS end device address
	genericDev uint64
	// additional is set when this collection decoded the processor's page 10.
	additional bool
}

type sesResult struct {
	config        *ses.Configuration
	status        *ses.Status
	read          v1.EnclosureRead
	fixed         bool
	additional    bool // page 10 was decoded and applied
	ambiguous     bool
	commandFailed bool // a command timed out or failed in transport
}

// readProcessors discovers enclosure processors from sysfs and, when a
// transport is present, reads their SES pages. SES commands go only to
// devices whose SCSI peripheral type is enclosure services.
func (c *driveCollector) readProcessors(ctx context.Context, m *v1.Metadata) []*linuxProcessor {
	processors := c.discoverProcessors(ctx, m)
	if len(processors) == 0 || ctx.Err() != nil {
		return processors
	}
	if c.ses == nil {
		for _, p := range processors {
			p.proc.Read = v1.EnclosureRead_ENCLOSURE_READ_NOT_GRANTED
		}
		limitation(m, "enclosure queries are not granted; slots use kernel and HBA numbering and have no status")
		return processors
	}
	results := make(chan indexedSESResult, len(processors))
	started := c.startSESReads(ctx, processors, results)
	c.awaitSESReads(ctx, processors, started, results, m)
	present := make(map[uint64]bool, len(processors))
	for _, p := range processors {
		present[p.genericDev] = true
	}
	c.numbering.retain(present)
	for _, p := range processors {
		if p.proc.GetRead() != v1.EnclosureRead_ENCLOSURE_READ_COMPLETE {
			limitation(m, "some enclosure processors were not read completely; their slots name drives only "+
				"from evidence that does not need the missing pages")
			break
		}
	}
	return processors
}

type indexedSESResult struct {
	result sesResult
	at     int
}

// startSESReads starts one bounded reader per idle processor. Each reader
// holds its processor's gate until the kernel returns, even after the
// collection has stopped waiting for it.
func (c *driveCollector) startSESReads(
	ctx context.Context, processors []*linuxProcessor, results chan<- indexedSESResult,
) []bool {
	workers := make(chan struct{}, linuxSESWorkers)
	started := make([]bool, len(processors))
	for at, p := range processors {
		switch {
		case knownRiskProcessor(p.vendor, p.product):
			p.proc.Read = v1.EnclosureRead_ENCLOSURE_READ_REFUSED_KNOWN_RISK
			continue
		case p.generic == "":
			p.proc.Read = v1.EnclosureRead_ENCLOSURE_READ_NO_GENERIC_DEVICE
			continue
		}
		keys := processorKeys(p)
		if refused := c.busy.acquire(p.genericDev, keys); refused != v1.EnclosureRead_ENCLOSURE_READ_UNSPECIFIED {
			p.proc.Read = refused
			continue
		}
		started[at] = true
		node, dev, dir := filepath.Join(c.roots.dev, p.generic), p.genericDev, p.dir
		go func() {
			select {
			case workers <- struct{}{}:
			case <-ctx.Done():
				c.busy.release(dev, keys, false)
				results <- indexedSESResult{sesResult{read: v1.EnclosureRead_ENCLOSURE_READ_TIMEOUT}, at}
				return
			}
			result := c.readProcessorPages(ctx, node, dev, dir)
			<-workers
			c.busy.release(dev, keys, result.commandFailed)
			results <- indexedSESResult{result, at}
		}()
	}
	return started
}

// awaitSESReads applies results until every reader answered or the SES
// deadline passed; unanswered processors are reported as timed out.
func (c *driveCollector) awaitSESReads(
	ctx context.Context, processors []*linuxProcessor, started []bool, results <-chan indexedSESResult,
	m *v1.Metadata,
) {
	pending := 0
	for _, waiting := range started {
		if waiting {
			pending++
		}
	}
	for ; pending > 0; pending-- {
		select {
		case r := <-results:
			c.applySESResult(processors[r.at], r.result, m)
			started[r.at] = false
		case <-ctx.Done():
			for at, waiting := range started {
				if waiting {
					processors[at].proc.Read = v1.EnclosureRead_ENCLOSURE_READ_TIMEOUT
				}
			}
			return
		}
	}
}

func (c *driveCollector) applySESResult(p *linuxProcessor, r sesResult, m *v1.Metadata) {
	p.proc.Read = r.read
	if r.config == nil {
		return
	}
	p.config, p.status = r.config, r.status
	p.additional = r.additional
	if c.numbering.apply(p.genericDev, r.config, r.status, &r) {
		limitation(m, "slot numbers reused from an earlier read of the same enclosure configuration generation")
	}
	if r.config.LogicalID != 0 {
		p.proc.LogicalIdentifier = &r.config.LogicalID
	}
	p.proc.Generation = &r.config.Generation
	p.proc.RelativeId = new(uint32(r.config.RelativeID))
	if r.ambiguous {
		limitation(m, "an enclosure reported additional element status with ambiguous element indexes; it was not used")
	}
	if r.fixed {
		limitation(m, "an enclosure reported element indexes that include overall elements without EIIOE")
	}
}

// readProcessorPages runs on its own goroutine. It reads only immutable
// arguments and stops issuing commands once the collection ends.
func (c *driveCollector) readProcessorPages(ctx context.Context, node string, dev uint64, dir string) sesResult {
	if ctx.Err() != nil {
		return sesResult{read: v1.EnclosureRead_ENCLOSURE_READ_TIMEOUT}
	}
	device, err := c.ses.Open(node, dev)
	if err != nil {
		return sesResult{read: sesReadState(err)}
	}
	defer func() { _ = device.Close() }()
	if !stillEnclosureProcessor(node, dev, dir) {
		return sesResult{read: v1.EnclosureRead_ENCLOSURE_READ_NODE_MISMATCH}
	}
	buf := make([]byte, ses.MaxPageBytes)
	var commands int
	var failed bool
	read := func(page ses.Page) ([]byte, error) {
		if ctx.Err() != nil {
			return nil, ses.ErrTimeout
		}
		if commands == linuxSESPages {
			return nil, ses.ErrDevice
		}
		commands++
		clear(buf) // A short transfer without residual must not expose an earlier page.
		n, readErr := device.ReceiveDiagnostic(page, buf)
		if errors.Is(readErr, ses.ErrTimeout) || errors.Is(readErr, ses.ErrTransport) {
			failed = true // The kernel may have aborted or reset; do not repeat that soon.
		}
		if readErr != nil {
			return nil, readErr
		}
		if n < 0 || n > len(buf) {
			return nil, ses.ErrDevice
		}
		return buf[:n], nil
	}
	result := readRequiredPages(read)
	if result.status != nil {
		readOptionalPages(read, &result)
	}
	result.commandFailed = failed
	return result
}

func readRequiredPages(read func(ses.Page) ([]byte, error)) sesResult {
	page, err := read(ses.PageConfiguration)
	if err != nil {
		return sesResult{read: sesReadState(err)}
	}
	config, err := ses.ParseConfiguration(page)
	if err != nil {
		return sesResult{read: sesReadState(err)}
	}
	if page, err = read(ses.PageStatus); err != nil {
		return sesResult{read: sesReadState(err)}
	}
	status, err := config.ParseStatus(page)
	if err != nil {
		return sesResult{read: sesReadState(err)}
	}
	return sesResult{config: config, status: status, read: v1.EnclosureRead_ENCLOSURE_READ_COMPLETE}
}

// stillEnclosureProcessor rechecks sysfs after the open: the node number may
// have been reassigned between the first sysfs read and the open.
func stillEnclosureProcessor(node string, dev uint64, dir string) bool {
	current, ok := linuxBlockNumber(filepath.Join(dir, "scsi_generic", filepath.Base(node)))
	kind, err := readSmall(filepath.Join(dir, "type"))
	return ok && current == dev && err == nil && kind == linuxEnclosureType
}

// readOptionalPages adds labels and additional status. A failure keeps the
// status page and marks the read partial; a timeout stops further commands.
func readOptionalPages(read func(ses.Page) ([]byte, error), result *sesResult) {
	page, err := read(ses.PageElementDescriptor)
	if err == nil {
		err = result.status.ApplyDescriptors(page)
	}
	if errors.Is(err, ses.ErrUnsupported) {
		err = nil // Page 7 is optional; the device answered, so page 10 may follow.
	}
	if err != nil {
		result.read = v1.EnclosureRead_ENCLOSURE_READ_PARTIAL
		if !errors.Is(err, ses.ErrMalformed) && !errors.Is(err, ses.ErrChanged) {
			return // A failed command is not followed by another one.
		}
	}
	if page, err = read(ses.PageAdditionalStatus); err == nil {
		result.fixed, err = result.status.ApplyAdditional(page)
		result.additional, result.ambiguous = err == nil, errors.Is(err, ses.ErrAmbiguous)
	}
	if err != nil {
		result.read = v1.EnclosureRead_ENCLOSURE_READ_PARTIAL
	}
}

func sesReadState(err error) v1.EnclosureRead {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return v1.EnclosureRead_ENCLOSURE_READ_NO_GENERIC_DEVICE
	case errors.Is(err, os.ErrPermission):
		return v1.EnclosureRead_ENCLOSURE_READ_PERMISSION_DENIED
	case errors.Is(err, ses.ErrNodeMismatch):
		return v1.EnclosureRead_ENCLOSURE_READ_NODE_MISMATCH
	case errors.Is(err, ses.ErrTimeout):
		return v1.EnclosureRead_ENCLOSURE_READ_TIMEOUT
	case errors.Is(err, ses.ErrMalformed):
		return v1.EnclosureRead_ENCLOSURE_READ_MALFORMED
	case errors.Is(err, ses.ErrChanged):
		return v1.EnclosureRead_ENCLOSURE_READ_CHANGED
	default:
		return v1.EnclosureRead_ENCLOSURE_READ_DEVICE_ERROR
	}
}

func (c *driveCollector) discoverProcessors(ctx context.Context, m *v1.Metadata) []*linuxProcessor {
	devices := filepath.Join(c.roots.sys, "bus/scsi/devices")
	var processors []*linuxProcessor
	names, _ := readLinuxDirNamesLimit(devices, linuxClassEntries, m)
	for _, name := range names {
		if ctx.Err() != nil {
			return processors
		}
		if !validSCSIAddress(name) {
			continue // Hosts and targets share this directory.
		}
		dir, ok := linuxDevicePath(c.roots, filepath.Join(devices, name))
		if !ok {
			continue
		}
		if kind, err := readSmall(filepath.Join(dir, "type")); err != nil || kind != linuxEnclosureType {
			continue
		}
		if len(processors) == linuxMaxProcessors {
			limitation(m, "enclosure scan reached its processor limit")
			break
		}
		processors = append(processors, c.readProcessor(name, dir, m))
	}
	return processors
}

func validSCSIAddress(name string) bool {
	parts := strings.Split(name, ":")
	if len(parts) != linuxSCSIAddressParts {
		return false
	}
	for _, part := range parts {
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return false
		}
	}
	return true
}

func (c *driveCollector) readProcessor(name, dir string, m *v1.Metadata) *linuxProcessor {
	p := &linuxProcessor{proc: &v1.EnclosureProcessor{ScsiAddress: name}, dir: dir}
	p.vendor = readLinuxIdentity(filepath.Join(dir, "vendor"))
	p.product = readLinuxIdentity(filepath.Join(dir, "model"))
	p.revision = readLinuxIdentity(filepath.Join(dir, "rev"))
	a := readLinuxAncestry(c.roots, dir)
	if a.host != "" {
		p.proc.HostDriver = readLinuxText(filepath.Join(a.host, "scsi_host", filepath.Base(a.host), "proc_name"))
		p.proc.BehindRaidController = linuxRAIDDriver(p.proc.GetHostDriver())
	}
	if a.pci != "" && printableLinuxText(a.pci) {
		p.proc.ControllerPci = &a.pci
	}
	if a.endDevice != "" {
		attributes := filepath.Join(a.endDevice, "sas_device", filepath.Base(a.endDevice))
		p.sasAddress = readLinuxHex(filepath.Join(attributes, "sas_address"))
		if linuxEnclosureIdentifierSafe(p.proc.GetHostDriver()) {
			p.proc.FirmwareEnclosureIdentifier = readLinuxHex(filepath.Join(attributes, "enclosure_identifier"))
		}
	}
	for _, generic := range readLinuxDirNames(filepath.Join(dir, "scsi_generic"), m) {
		if !numericSuffix(generic, "sg") {
			continue
		}
		if dev, ok := linuxBlockNumber(filepath.Join(dir, "scsi_generic", generic)); ok {
			p.generic, p.genericDev = generic, dev
			p.proc.GenericDevice = &p.generic
		}
		break
	}
	for _, enclosure := range readLinuxDirNames(filepath.Join(dir, "enclosure"), m) {
		root := filepath.Join(dir, "enclosure", enclosure)
		p.proc.LogicalIdentifier = readLinuxHex(filepath.Join(root, "id"))
		p.components = c.readComponents(root, m)
		break
	}
	return p
}

// readComponents reads the kernel's enclosure components without reading
// status attributes: each status read would issue an SES command.
func (c *driveCollector) readComponents(root string, m *v1.Metadata) []linuxComponent {
	var components []linuxComponent
	for _, name := range readLinuxDirNames(root, m) {
		path := filepath.Join(root, name)
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			continue
		}
		slot := readLinuxUint32(filepath.Join(path, "slot"))
		if slot == nil {
			continue // power and other attribute groups are not components.
		}
		component := linuxComponent{slot: *slot}
		if device, ok := linuxDevicePath(c.roots, filepath.Join(path, "device")); ok {
			component.device = device
		}
		components = append(components, component)
	}
	return components
}
