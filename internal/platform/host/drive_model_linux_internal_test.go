//go:build linux

package host

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/ses"
)

// A shelf model knows the true drive of every bay. It renders SES pages, the
// kernel's enclosure components (simulated like ses.c: an in-order walk over
// page 10 when a device is added, keeping old values for INVALID
// descriptors, phy 0's address only, links to the first matching component),
// sysfs, and HBA firmware bay numbers, so a test can check every collected
// slot against the truth, in passive and active mode, across a drive move.

type bayState int

const (
	bayEmpty bayState = iota
	bayPresent
	bayFailed  // installed; the OS presents no path
	bayPhyDown // installed and failed; page 10 reports no address
)

type firmwareScheme int

const (
	firmwareNone     firmwareScheme = iota
	firmwareExact                   // bay identifier equals the SES slot number
	firmwareShifted                 // off by one from the SES slot number
	firmwareReversed                // numbered from the other end
	firmwarePermuted                // an arbitrary permutation of the SES numbers
)

type kernelState int

const (
	kernelNone     kernelState = iota // no ses module: no enclosure components
	kernelNoPage10                    // components numbered 0..N-1, no links
	kernelWalked                      // components built by the in-order walk
)

type sesAccess int

const (
	sesComplete sesAccess = iota
	sesNoPage10
	sesNoPage7
	sesNoPage2
	sesDenied
)

type rerunMode int

const (
	rerunNone        rerunMode = iota
	rerunPage10Fails           // second collection: page 10 fails everywhere
	rerunMove                  // second collection: one drive moved to an empty bay
)

type modelType struct {
	kind  byte
	count int
}

type modelSide struct {
	dead      []bool // per bay position: this side's path is down
	perm      []int  // firmwarePermuted numbering
	fwID      uint64 // HBA firmware enclosure identifier
	present   bool   // the host has an HBA on this side
	processor bool   // the side's enclosure processor is visible
	ses       sesAccess
	kernel    kernelState
	firmware  firmwareScheme
	shift     int
}

type shelfModel struct {
	types        []modelType // page 1 order; exactly one slot type
	optional     map[int]bool
	bays         []bayState // initial state; drive identity is the initial bay
	noAddress    []bool     // per drive: page 10 lists no address for it
	noBay        []bool     // per drive: the HBA reports no enclosure or bay for it
	sides        [2]modelSide
	move         [2]int // rerunMove: from, to
	id           uint64
	base         uint32 // SES slot number of bay 0
	rerun        rerunMode
	slotKind     byte
	eiioe        byte
	eip          bool
	defect       bool // EIP indexes count overall elements although EIIOE is 0
	bothPorts    bool // each processor reports both ports of a drive
	onePhy       bool // each processor lists only its own port's phy
	portOrder    bool // phys are listed in drive-port order, not own port first
	invalidEmpty bool // empty bays have INVALID descriptors
	perIOMID     bool // each IOM reports its own page 1 logical identifier
	singleIOM    bool // the shelf has one enclosure services process
	oldKernel    bool // a device is linked into at most one enclosure (up to 6.16)
	active       bool // the broker is granted enclosure queries
}

func (m *shelfModel) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "types=%v optional=%v bays=%v noAddress=%v noBay=%v base=%d eip=%v eiioe=%d defect=%v "+
		"bothPorts=%v onePhy=%v portOrder=%v invalidEmpty=%v perIOMID=%v singleIOM=%v oldKernel=%v active=%v "+
		"rerun=%d move=%v id=%#x",
		m.types, m.optional, m.bays, m.noAddress, m.noBay, m.base, m.eip, m.eiioe, m.defect, m.bothPorts, m.onePhy,
		m.portOrder, m.invalidEmpty, m.perIOMID, m.singleIOM, m.oldKernel, m.active, m.rerun, m.move, m.id)
	for s, side := range m.sides {
		fmt.Fprintf(
			&b,
			"\n side %d: present=%v processor=%v ses=%d kernel=%d firmware=%d shift=%d perm=%v fwID=%#x dead=%v",
			s,
			side.present,
			side.processor,
			side.ses,
			side.kernel,
			side.firmware,
			side.shift,
			side.perm,
			side.fwID,
			side.dead,
		)
	}
	return b.String()
}

func wwnOf(drive int) string { return "naa.5000c5aa0000" + fmt.Sprintf("%04x", drive) }

// addressOf is the SAS address of a drive's port; it moves with the drive.
func addressOf(drive, port int) uint64 {
	return 0x5000c50000000000 + uint64(drive)<<8 + uint64(port) + 1
}

// occupant returns the drive (its initial bay) in a bay at a run, or -1.
func (m *shelfModel) occupant(run, bay int) int {
	if run == 1 && m.rerun == rerunMove {
		switch bay {
		case m.move[0]:
			return -1
		case m.move[1]:
			return m.move[0]
		}
	}
	if m.bays[bay] == bayEmpty {
		return -1
	}
	return bay
}

func (m *shelfModel) state(run, bay int) bayState {
	if drive := m.occupant(run, bay); drive >= 0 {
		return m.bays[drive]
	}
	return bayEmpty
}

func (m *shelfModel) installed(run, bay int) bool { return m.state(run, bay) != bayEmpty }

// visible reports whether the host sees the drive in a bay through side.
func (m *shelfModel) visible(run, bay, side int) bool {
	s := m.sides[side]
	return m.state(run, bay) == bayPresent && s.present && !s.dead[bay]
}

func (m *shelfModel) seen(run, bay int) bool { return m.visible(run, bay, 0) || m.visible(run, bay, 1) }

// firmwareBay is the HBA's number of a bay position.
func (m *shelfModel) firmwareBay(bay, side int) (uint32, bool) {
	s := m.sides[side]
	number := int(m.base) + bay
	switch s.firmware {
	case firmwareExact:
	case firmwareShifted:
		number += s.shift
	case firmwareReversed:
		number = int(m.base) + len(m.bays) - 1 - bay
	case firmwarePermuted:
		number = int(m.base) + s.perm[bay]
	case firmwareNone:
		return 0, false
	}
	if number < 0 {
		return 0, false
	}
	return uint32(number), true
}

func (m *shelfModel) logicalID(side int) uint64 {
	if m.perIOMID && side == 1 && m.id != 0 {
		return m.id ^ 0x10
	}
	return m.id
}

// elements lists page 1 element kinds in order and maps each element index
// to its bay, or -1.
func (m *shelfModel) elements() ([]byte, []int) {
	var kinds []byte
	var bayOf []int
	bay := 0
	for _, t := range m.types {
		for range t.count {
			kinds = append(kinds, t.kind)
			if t.kind == m.slotKind {
				bayOf = append(bayOf, bay)
				bay++
			} else {
				bayOf = append(bayOf, -1)
			}
		}
	}
	return kinds, bayOf
}

func eligibleKind(kind byte) bool {
	switch kind {
	case 0x01, 0x07, 0x14, 0x15, 0x17, 0x18:
		return true
	default:
		return false
	}
}

// modelDescriptor is one rendered page 10 descriptor.
type modelDescriptor struct {
	bytes     []byte
	addresses []uint64
	phy0      uint64
	element   int
	slot      byte
	device    bool
	invalid   bool
}

// descriptors renders page 10 of one side in page order.
func (m *shelfModel) descriptors(run, side int) []modelDescriptor {
	var out []modelDescriptor
	element, overall := 0, 0
	first := m.firstSlot()
	for ti, t := range m.types {
		overall++ // the type's overall element
		for range t.count {
			index := element
			if m.eiioe == 1 || m.defect {
				index = element + overall
			}
			switch {
			case t.kind == m.slotKind:
				out = append(out, m.deviceDescriptor(run, element-first, side, element, byte(index)))
			case eligibleKind(t.kind) && m.optional[ti]:
				d := modelDescriptor{element: element, bytes: []byte{0x06, 2, 0, 1 << 6}}
				if m.eip {
					d.bytes = []byte{0x16, 6, m.eiioe, byte(index), 0, 1 << 6, 0, 0}
				}
				out = append(out, d)
			}
			element++
		}
	}
	return out
}

func (m *shelfModel) firstSlot() int {
	first := 0
	for _, t := range m.types {
		if t.kind == m.slotKind {
			return first
		}
		first += t.count
	}
	return first
}

// phys lists the phy addresses one IOM reports for the drive in a bay.
func (m *shelfModel) phys(run, bay, side int) []uint64 {
	drive := m.occupant(run, bay)
	state := m.state(run, bay)
	if state == bayEmpty {
		return []uint64{0}
	}
	if m.onePhy {
		if state == bayPhyDown || m.noAddress[drive] {
			return []uint64{0}
		}
		return []uint64{addressOf(drive, side)}
	}
	phys := []uint64{0, 0}
	if state == bayPhyDown || m.noAddress[drive] {
		return phys
	}
	own, other := 0, 1
	if m.portOrder {
		own, other = side, 1-side
	}
	phys[own] = addressOf(drive, side)
	if m.bothPorts {
		phys[other] = addressOf(drive, 1-side)
	}
	return phys
}

func (m *shelfModel) deviceDescriptor(run, bay, side, element int, index byte) modelDescriptor {
	d := modelDescriptor{element: element, device: true, slot: byte(int(m.base) + bay)}
	phys := m.phys(run, bay, side)
	d.invalid = m.invalidEmpty && m.state(run, bay) == bayEmpty
	flags := byte(0x06)
	if d.invalid {
		flags |= 0x80
	}
	header := []byte{flags, 0, byte(len(phys)), 0}
	if m.eip {
		header = []byte{flags | 0x10, 0, m.eiioe, index, byte(len(phys)), 0, 0, d.slot}
	}
	d.bytes = header
	for _, address := range phys {
		phy := make([]byte, 28)
		binary.BigEndian.PutUint64(phy[12:20], address)
		d.bytes = append(d.bytes, phy...)
		if address != 0 {
			d.addresses = append(d.addresses, address)
		}
	}
	d.phy0 = phys[0]
	d.bytes[1] = byte(len(d.bytes) - 2)
	return d
}

func modelPage(code byte, body []byte) []byte {
	b := make([]byte, 8+len(body))
	b[0] = code
	binary.BigEndian.PutUint16(b[2:4], uint16(4+len(body)))
	binary.BigEndian.PutUint32(b[4:8], 1)
	copy(b[8:], body)
	return b
}

func (m *shelfModel) pages(run, side int) map[ses.Page][]byte {
	processes := byte(2)
	if m.singleIOM {
		processes = 1
	}
	enclosure := make([]byte, 40)
	enclosure[0], enclosure[2], enclosure[3] = byte(side+1)<<4|processes, byte(len(m.types)), 36
	binary.BigEndian.PutUint64(enclosure[4:12], m.logicalID(side))
	copy(enclosure[12:], "EXAMPLE SHELF-MODEL     0001")
	headers := make([]byte, 0, 4*len(m.types))
	for _, t := range m.types {
		headers = append(headers, t.kind, byte(t.count), 0, 0)
	}
	config := slices.Concat(enclosure, headers)
	var status, labels []byte
	_, bayOf := m.elements()
	element := 0
	for _, t := range m.types {
		status = append(status, 0, 0, 0, 0)
		labels = append(labels, 0, 0, 0, 0)
		for range t.count {
			code := byte(ses.StatusOK)
			text := ""
			if bay := bayOf[element]; bay >= 0 {
				text, code = "Bay "+strconv.Itoa(bay), m.bayStatus(run, bay)
			}
			status = append(status, code, 0, 0, 0)
			labels = append(labels, 0, 0, 0, byte(len(text)))
			labels = append(labels, text...)
			element++
		}
	}
	var additional []byte
	for _, d := range m.descriptors(run, side) {
		additional = append(additional, d.bytes...)
	}
	return sesPages(modelPage(0x01, config), modelPage(0x02, status), modelPage(0x07, labels),
		modelPage(0x0a, additional))
}

func (m *shelfModel) bayStatus(run, bay int) byte {
	switch m.state(run, bay) {
	case bayEmpty:
		return ses.StatusNotInstalled
	case bayFailed, bayPhyDown:
		return ses.StatusCritical
	case bayPresent:
	}
	return ses.StatusOK
}

// kernelComp is one simulated kernel enclosure component.
type kernelComp struct {
	slot int    // -1 until an EIP descriptor sets it; then the sysfs slot is the number
	addr uint64 // phy 0's address of the last valid descriptor
	link uint64 // SAS address of the linked device, or 0
}

// kernelWalk is ses_enclosure_data_process: one descriptor per eligible
// element in element order; INVALID descriptors keep the old values.
func (m *shelfModel) kernelWalk(comps []kernelComp, descriptors []modelDescriptor) {
	kinds, _ := m.elements()
	next, component := 0, 0
	for _, kind := range kinds {
		if !eligibleKind(kind) {
			continue
		}
		var d *modelDescriptor
		if next < len(descriptors) {
			d = &descriptors[next]
			next++
		}
		if kind != m.slotKind {
			continue
		}
		c := &comps[component]
		component++
		if d == nil || d.invalid {
			continue
		}
		if m.eip {
			c.slot = int(d.bytes[7])
		}
		c.addr = 0
		if d.device {
			c.addr = d.phy0
		}
	}
}

// kernelLinks links a device to the first component with its address, in
// each enclosure or, with an old kernel, only in the first one that matches.
// refresh re-walks an enclosure's page 10 before matching, as a device add does.
func (m *shelfModel) kernelLinks(comps [2][]kernelComp, address uint64, refresh func(side int)) {
	for side := range comps {
		if comps[side] == nil {
			continue
		}
		if refresh != nil {
			refresh(side)
		}
		for i := range comps[side] {
			if comps[side][i].addr == address && address != 0 {
				comps[side][i].link = address
				if m.oldKernel {
					return
				}
				break
			}
		}
	}
}

// kernelRuns simulates the kernel components of each side for both runs.
func (m *shelfModel) kernelRuns() [2][2][]kernelComp {
	var runs [2][2][]kernelComp
	comps := m.kernelBoot()
	walked := m.walkedSides(&comps)
	for drive := range m.bays {
		for _, address := range m.devicesOf(0, drive) {
			m.kernelLinks(walked, address, nil)
		}
	}
	runs[0] = cloneComps(comps)
	if m.rerun == rerunMove {
		m.kernelMove(walked)
	}
	runs[1] = cloneComps(comps)
	return runs
}

// kernelBoot builds each side's components and walks page 10 once.
func (m *shelfModel) kernelBoot() [2][]kernelComp {
	var comps [2][]kernelComp
	for side, s := range m.sides {
		if !s.present || !s.processor || s.kernel == kernelNone {
			continue
		}
		comps[side] = make([]kernelComp, len(m.bays))
		for i := range comps[side] {
			comps[side][i].slot = -1
		}
		if s.kernel == kernelWalked {
			m.kernelWalk(comps[side], m.descriptors(0, side))
		}
	}
	return comps
}

// kernelMove removes the moved drive's devices and adds them again at the
// new bay: each add re-walks page 10, then links to the first match.
func (m *shelfModel) kernelMove(walked [2][]kernelComp) {
	moved := m.move[0]
	before := m.devicesOf(0, moved)
	for side := range walked {
		for i := range walked[side] {
			if slices.Contains(before, walked[side][i].link) {
				walked[side][i].link = 0
			}
		}
	}
	for _, address := range m.devicesOf(1, moved) {
		m.kernelLinks(walked, address, func(side int) { m.kernelWalk(walked[side], m.descriptors(1, side)) })
	}
}

// devicesOf lists the SAS addresses of the paths the host sees to a drive.
func (m *shelfModel) devicesOf(run, drive int) []uint64 {
	var out []uint64
	for bay := range m.bays {
		if m.occupant(run, bay) != drive {
			continue
		}
		for side := range m.sides {
			if m.visible(run, bay, side) {
				out = append(out, addressOf(drive, side))
			}
		}
	}
	return out
}

// walkedSides returns the components that take part in walks and links.
func (m *shelfModel) walkedSides(comps *[2][]kernelComp) [2][]kernelComp {
	var walked [2][]kernelComp
	for side := range comps {
		if m.sides[side].kernel == kernelWalked {
			walked[side] = comps[side]
		}
	}
	return walked
}

func cloneComps(comps [2][]kernelComp) [2][]kernelComp {
	return [2][]kernelComp{slices.Clone(comps[0]), slices.Clone(comps[1])}
}

// modelRender collects what render produces per generic node.
type modelRender struct {
	pages    map[string]map[ses.Page][]byte
	errs     map[string]map[ses.Page]error
	openErrs map[string]error
	devices  map[uint64]string
	dirs     map[string]int // processor directory to side
}

// render builds sysfs for one run and returns the SES pages and errors per
// generic node.
func (m *shelfModel) render(f *sysfsFixture, run int, kernel [2][]kernelComp) *modelRender {
	r := &modelRender{pages: map[string]map[ses.Page][]byte{}, errs: map[string]map[ses.Page]error{},
		openErrs: map[string]error{}, devices: map[uint64]string{}, dirs: map[string]int{}}
	for side := range m.sides {
		if m.sides[side].present {
			m.renderSide(f, r, run, side)
		}
	}
	// Components link devices of both sides, so they are written last.
	for dir, side := range r.dirs {
		if kernel[side] == nil {
			continue
		}
		enclosure := dir + "/enclosure/" + filepath.Base(dir)
		f.write(enclosure+"/id", "0x"+strconv.FormatUint(m.logicalID(side), 16))
		for i, c := range kernel[side] {
			name := enclosure + "/c" + strconv.Itoa(i)
			slot := c.slot
			if slot < 0 {
				slot = i
			}
			f.write(name+"/slot", strconv.Itoa(slot))
			if device := r.devices[c.link]; c.link != 0 && device != "" {
				f.link(name+"/device", device)
			}
		}
	}
	return r
}

// renderSide adds one HBA, its expander, the drives it sees and its processor.
func (m *shelfModel) renderSide(f *sysfsFixture, r *modelRender, run, side int) {
	s := m.sides[side]
	host := 6 + side
	h := strconv.Itoa(host)
	hba := f.scsiHost(f.pci("0000:00:02.0", "0000:1"+strconv.Itoa(side)+":00.0"), host, "mpt3sas")
	expander := f.sasNode(hba, "expander-"+h+":0", 0x500304800a000000+uint64(host), nil)
	for bay := range m.bays {
		if !m.visible(run, bay, side) {
			continue
		}
		drive := m.occupant(run, bay)
		attributes := map[string]string{}
		if number, ok := m.firmwareBay(bay, side); ok && !m.noBay[drive] {
			attributes["enclosure_identifier"] = "0x" + strconv.FormatUint(s.fwID, 16)
			attributes["bay_identifier"] = strconv.FormatUint(uint64(number), 10)
		}
		target := h + ":0:" + strconv.Itoa(bay)
		end := f.sasNode(expander, "end_device-"+target, addressOf(drive, side), attributes)
		device := f.scsiDevice(end, target+":0", 0, map[string]string{
			"vendor": "SEAGATE", "model": "ST12000NM0027", "wwid": wwnOf(drive), "state": "running",
		})
		name := "sd" + string(rune('a'+side)) + string(rune('a'+bay))
		f.block(device, name, strconv.Itoa(64+host)+":"+strconv.Itoa(16*bay), 1000)
		r.devices[addressOf(drive, side)] = device
	}
	if !s.processor {
		return
	}
	attributes := map[string]string{"bay_identifier": "0"}
	if s.firmware != firmwareNone {
		attributes["enclosure_identifier"] = "0x" + strconv.FormatUint(s.fwID, 16)
	}
	end := f.sasNode(expander, "end_device-"+h+":0:24", 0x500304800a0000ff+uint64(host)<<8, attributes)
	dir := f.scsiDevice(end, h+":0:24:0", 13, map[string]string{
		"vendor": "EXAMPLE", "model": "SHELF-MODEL", "rev": "0001",
	})
	generic := "sg" + h
	f.write(dir+"/scsi_generic/"+generic+"/dev", "21:"+h)
	r.dirs[dir] = side
	r.pages[generic] = m.pages(run, side)
	switch {
	case run == 1 && m.rerun == rerunPage10Fails, s.ses == sesNoPage10:
		r.errs[generic] = pageError(ses.PageAdditionalStatus, ses.ErrDevice)
	case s.ses == sesNoPage7:
		r.errs[generic] = pageError(ses.PageElementDescriptor, ses.ErrDevice)
	case s.ses == sesNoPage2:
		r.errs[generic] = pageError(ses.PageStatus, ses.ErrDevice)
	case s.ses == sesDenied:
		r.openErrs[generic] = errFixturePermission
	}
}

// slotKey splits a slot record id into its scale letter and number.
func slotKey(id string) (byte, int) {
	key := id[strings.LastIndexByte(id, '/')+1:]
	if i := strings.IndexByte(key, '-'); i >= 0 {
		key = key[i+1:]
	}
	n, err := strconv.Atoi(key[1:])
	if err != nil {
		return key[0], -1
	}
	return key[0], n
}

// slotBay returns the bay an SES slot key denotes, or -1.
func (m *shelfModel) slotBay(scale byte, n int) int {
	switch scale {
	case 'n':
		return n - int(m.base)
	case 'e':
		_, bayOf := m.elements()
		if n >= 0 && n < len(bayOf) {
			return bayOf[n]
		}
	}
	return -1
}

// driveOf returns the drive a drive key names, or -1.
func (m *shelfModel) driveOf(key string) int {
	for drive := range m.bays {
		if key == "wwn:"+wwnOf(drive) {
			return drive
		}
	}
	return -1
}

// checkModelTruth asserts the acceptance property on every slot of one run:
// a named drive is the true drive of the slot's bay (on the slot's scale),
// NO_OS_DEVICE is reported only for an installed drive this host does not
// see, and every enclosure lists one scale and counts only its slots.
func checkModelTruth(m *shelfModel, run int, records map[string]*v1.Record) error {
	seen := map[string]string{}
	count := map[string]uint32{}
	scales := map[string]v1.SlotNumberSource{}
	for id, record := range records {
		slot := record.GetDriveSlot()
		if slot == nil {
			continue
		}
		named := slot.GetDriveKey()
		if (named != "") != (slot.GetOccupancy() == v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED) {
			return fmt.Errorf("%s: drive %q with occupancy %v", id, named, slot.GetOccupancy())
		}
		if named != "" {
			if other, ok := seen[named]; ok {
				return fmt.Errorf("drive %s named by %s and %s", named, other, id)
			}
			seen[named] = id
			if len(slot.GetConflicts()) != 0 {
				return fmt.Errorf("%s names %s despite conflicts %v", id, named, slot.GetConflicts())
			}
		}
		scale, _ := slotKey(id)
		if err := checkScale(scales, slot.GetEnclosureId(), scale); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		count[slot.GetEnclosureId()]++
		if err := m.checkSlotTruth(run, id, slot); err != nil {
			return err
		}
	}
	return checkEnclosureScales(records, scales, count)
}

func scaleOf(scale byte) v1.SlotNumberSource {
	switch scale {
	case 'n', 'e':
		return v1.SlotNumberSource_SLOT_NUMBER_SOURCE_SES
	case 'k':
		return v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL
	case 'b':
		return v1.SlotNumberSource_SLOT_NUMBER_SOURCE_FIRMWARE
	}
	return v1.SlotNumberSource_SLOT_NUMBER_SOURCE_UNSPECIFIED
}

func checkScale(scales map[string]v1.SlotNumberSource, enclosure string, scale byte) error {
	want := scaleOf(scale)
	if want == v1.SlotNumberSource_SLOT_NUMBER_SOURCE_UNSPECIFIED {
		return fmt.Errorf("unknown slot scale %c", scale)
	}
	if old, ok := scales[enclosure]; ok && old != want {
		return fmt.Errorf("enclosure %s lists scales %v and %v", enclosure, old, want)
	}
	scales[enclosure] = want
	return nil
}

func checkEnclosureScales(
	records map[string]*v1.Record, scales map[string]v1.SlotNumberSource, count map[string]uint32,
) error {
	for id, record := range records {
		enclosure := record.GetEnclosure()
		if enclosure == nil {
			continue
		}
		if enclosure.GetSlotCount() != count[id] {
			return fmt.Errorf("%s: slot_count %d for %d slots", id, enclosure.GetSlotCount(), count[id])
		}
		want, source := scales[id], enclosure.GetSlotNumberSource()
		if source == v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL_AND_FIRMWARE {
			source = v1.SlotNumberSource_SLOT_NUMBER_SOURCE_FIRMWARE // the "b" key scale
		}
		if count[id] != 0 && source != want {
			return fmt.Errorf("%s: scale %v but slots on %v", id, enclosure.GetSlotNumberSource(), want)
		}
	}
	return nil
}

func (m *shelfModel) checkSlotTruth(run int, id string, slot *v1.DriveSlot) error {
	scale, n := slotKey(id)
	named, occupancy := slot.GetDriveKey(), slot.GetOccupancy()
	if named != "" && (slot.GetJoin() == v1.SlotJoin_SLOT_JOIN_UNSPECIFIED ||
		slot.GetJoin() == v1.SlotJoin_SLOT_JOIN_KERNEL_LINK) {
		return fmt.Errorf("%s names %s by %v, which never names a drive", id, named, slot.GetJoin())
	}
	switch scale {
	case 'n', 'e':
		return m.checkBayTruth(run, id, m.slotBay(scale, n), named, occupancy)
	case 'b':
		// HBA numbering: the drive must be one the HBA numbers so on a path
		// this host sees now. With exact numbering that is the SES bay.
		if named != "" && !m.firmwareNames(run, n, m.driveOf(named)) {
			return fmt.Errorf("%s names %s, which no current HBA path numbers %d", id, named, n)
		}
	default:
		if named != "" || occupancy != v1.SlotOccupancy_SLOT_OCCUPANCY_UNSPECIFIED {
			return fmt.Errorf("%s: a %c slot names %q with %v", id, scale, named, occupancy)
		}
	}
	return nil
}

func (m *shelfModel) checkBayTruth(run int, id string, bay int, named string, occupancy v1.SlotOccupancy) error {
	switch {
	case bay < 0 || bay >= len(m.bays):
		return fmt.Errorf("%s: key does not denote a bay", id)
	case named != "" && (!m.seen(run, bay) || m.driveOf(named) != m.occupant(run, bay)):
		return fmt.Errorf("%s (bay %d, %v) names %s", id, bay, m.state(run, bay), named)
	case occupancy == v1.SlotOccupancy_SLOT_OCCUPANCY_NO_OS_DEVICE && (!m.installed(run, bay) || m.seen(run, bay)):
		return fmt.Errorf("%s (bay %d, %v, seen=%v) is NO_OS_DEVICE", id, bay, m.state(run, bay), m.seen(run, bay))
	case occupancy == v1.SlotOccupancy_SLOT_OCCUPANCY_EMPTY && m.installed(run, bay):
		return fmt.Errorf("%s (bay %d, %v) is EMPTY", id, bay, m.state(run, bay))
	}
	return nil
}

// firmwareNames reports whether an HBA numbers the drive's current bay so on
// a path this host sees.
func (m *shelfModel) firmwareNames(run, number, drive int) bool {
	for bay := range m.bays {
		if drive < 0 || m.occupant(run, bay) != drive {
			continue
		}
		for side := range m.sides {
			if n, ok := m.firmwareBay(bay, side); ok && !m.noBay[drive] && m.visible(run, bay, side) &&
				int(n) == number {
				return true
			}
		}
	}
	return false
}

// collectModel renders the model under root and runs one or two collections
// with one collector, re-rendering sysfs for the second.
func collectModel(t *testing.T, m *shelfModel, root string) ([]map[string]*v1.Record, error) {
	t.Helper()
	defer func() { _ = os.RemoveAll(root) }()
	kernel := m.kernelRuns()
	fake := &fakeSES{}
	var opener sesOpener
	if m.active {
		opener = fake
	}
	var c *driveCollector
	var runs []map[string]*v1.Record
	for run := range 1 + boolInt(m.rerun != rerunNone) {
		if err := os.RemoveAll(root); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			return nil, err
		}
		f := newSysfsFixtureAt(t, root)
		r := m.render(f, run, kernel[run])
		fake.mu.Lock()
		fake.pages, fake.errs, fake.openErr = r.pages, r.errs, r.openErrs
		fake.mu.Unlock()
		if c == nil {
			c = newDriveCollector(f.roots(), opener)
		}
		batch := collectFixtureBatch(t, c, 5*time.Second)
		records := make(map[string]*v1.Record, len(batch.GetRecords()))
		for _, record := range batch.GetRecords() {
			records[record.GetId()] = record
		}
		records["#metadata"] = &v1.Record{Id: strings.Join(batch.GetMetadata().GetLimitations(), "\n")}
		fake.mu.Lock()
		opened := len(fake.opened)
		fake.mu.Unlock()
		if !m.active && opened != 0 {
			return nil, fmt.Errorf("passive collection opened %d SES devices", opened)
		}
		runs = append(runs, records)
	}
	return runs, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
