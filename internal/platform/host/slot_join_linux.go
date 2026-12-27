//go:build linux

package host

import (
	"cmp"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/ses"
)

// Fixed texts. They name drive keys and slot ids, never serials alone.
const (
	firmwareOnlyEvidence     = "known only from HBA firmware enclosure and bay identifiers"
	conflictingProductReason = "another processor reports this logical identifier with a different product"
	contradictingSlotsReason = "another processor reports this logical identifier with contradicting slot evidence"
	duplicateSlotNumber      = "the processor reports this slot number for several elements"
	duplicateProcessorKey    = "the processor reports two elements that align to one slot"
	firmwareDisagreesWithSES = "HBA firmware bay numbers disagree with SES slot numbers for some drives"
	kernelFirmwareDisagree   = "kernel component slots and HBA bay numbers disagree; no slot is named from them"
	duplicateKernelSlot      = "the kernel reports this slot number for several components of one processor"
	reasonConflict           = "conflicting evidence; see conflicts"
	reasonNoStatus           = "enclosure status was not read"
	reasonProcesses          = "not every enclosure services process of the enclosure was read completely"
	reasonStatus             = "element status does not report an installed device"
	reasonNoAddress          = "no SAS address proves the device is absent"
	reasonPartialAddress     = "the enclosure does not report the SAS address of every port of the device"
	reasonBlockScan          = "block device scan incomplete"
	reasonSASList            = "SAS device list unavailable or incomplete"
	reasonPresent            = "the OS presents a SAS device with this slot's address"
	reasonPassthrough        = "a passthrough drive behind the RAID controller is not placed in any slot"
	maxMergedSlotAddresses   = 2 * ses.MaxSlotAddresses
)

// slotCandidate is one piece of strong evidence that a drive is in a slot.
type slotCandidate struct {
	drive *v1.PhysicalDrive
	join  v1.SlotJoin
}

// linuxSlotView is one processor's (or the HBA firmware's) view of one slot.
type linuxSlotView struct {
	slot       *v1.DriveSlot
	proc       *linuxProcessor // nil for views built from kernel and HBA numbers
	key        string
	prefix     string
	id         string
	candidates []slotCandidate
	procs      []*linuxProcessor
	element    int // SES individual element index, or -1
	phys       int // phy descriptors page 10 reports for the device
	status     bool
	raid       bool
	// allProcesses: every enclosure services process of the enclosure was read.
	allProcesses bool
}

func (v *linuxSlotView) add(drive *v1.PhysicalDrive, join v1.SlotJoin) {
	candidate := slotCandidate{drive, join}
	if drive != nil && !slices.Contains(v.candidates, candidate) {
		v.candidates = append(v.candidates, candidate)
	}
}

// drives lists the distinct drives named by evidence.
func (v *linuxSlotView) drives() []*v1.PhysicalDrive {
	var out []*v1.PhysicalDrive
	for _, c := range v.candidates {
		if !slices.Contains(out, c.drive) {
			out = append(out, c.drive)
		}
	}
	return out
}

func (v *linuxSlotView) conflict(text string) {
	v.slot.Conflicts = appendUnique(v.slot.GetConflicts(), text)
}

// occupancyProof holds the host-wide evidence needed to claim that an
// enclosure device has no OS device.
type occupancyProof struct {
	sasPresent map[uint64]bool // nil when the SAS device list is unknown or incomplete
	// passthrough lists drives the OS presents behind each RAID controller (PCI address).
	passthrough   map[string][]*v1.PhysicalDrive
	blockComplete bool
}

// passthroughPlaced reports that every passthrough drive behind the slot's
// RAID controllers is named by a slot, so this slot's device is not one of them.
func (proof occupancyProof) passthroughPlaced(v *linuxSlotView, named map[*v1.PhysicalDrive]bool) bool {
	for _, p := range v.procs {
		for _, drive := range proof.passthrough[p.proc.GetControllerPci()] {
			if !named[drive] {
				return false
			}
		}
	}
	return true
}

// passthroughDrives indexes drives with a path through a RAID controller.
func passthroughDrives(drives *linuxDrives) map[string][]*v1.PhysicalDrive {
	out := map[string][]*v1.PhysicalDrive{}
	for _, record := range drives.records {
		drive := record.GetPhysicalDrive()
		for _, path := range drive.GetPaths() {
			if pci := path.GetControllerPci(); path.ControllerPci != nil && linuxRAIDDriver(path.GetHostDriver()) &&
				!slices.Contains(out[pci], drive) {
				out[pci] = append(out[pci], drive)
			}
		}
	}
	return out
}

// readSASPresent lists every SAS address the OS presents, including end
// devices whose disk driver is not bound.
func readSASPresent(roots linuxRoots, m *v1.Metadata) map[uint64]bool {
	dir := filepath.Join(roots.sys, "class/sas_device")
	names, complete := readLinuxDirNamesLimit(dir, linuxClassEntries, m)
	if !complete {
		return nil
	}
	present := make(map[uint64]bool, len(names))
	for _, name := range names {
		address := readLinuxHex(filepath.Join(dir, name, "sas_address"))
		if address == nil {
			return nil
		}
		present[*address] = true
	}
	return present
}

// views builds one processor's SES slot views with SAS address evidence.
// Only page 2 lists SES slots; a processor without it contributes no views,
// and its enclosure is listed from kernel and HBA numbers instead.
func (p *linuxProcessor) views(drives *linuxDrives) []*linuxSlotView {
	if p.status == nil {
		return nil
	}
	views := make([]*linuxSlotView, 0, len(p.status.Slots))
	multiType := p.config.SlotTypes() > 1
	for i := range p.status.Slots {
		s := &p.status.Slots[i]
		v := &linuxSlotView{proc: p, element: int(s.ElementIndex), status: true, phys: s.Phys,
			raid: p.proc.GetBehindRaidController(), slot: sesSlot(s), procs: []*linuxProcessor{p}}
		if multiType {
			v.prefix = "s" + strconv.Itoa(int(s.Subenclosure)) + "t" + strconv.Itoa(int(s.ElementType)) + "-"
		}
		v.key = v.prefix + "e" + strconv.FormatUint(uint64(s.ElementIndex), 10)
		if s.HasSlotNumber {
			v.key = v.prefix + "n" + strconv.FormatUint(uint64(s.SlotNumber), 10)
		}
		views = append(views, v)
	}
	dedupeProcessorKeys(views)
	for _, v := range views {
		v.addSASEvidence(drives)
	}
	return views
}

// dedupeProcessorKeys never lets two elements of one processor share a slot.
func dedupeProcessorKeys(views []*linuxSlotView) {
	count := map[string]int{}
	for _, v := range views {
		count[v.key]++
	}
	for _, v := range views {
		if count[v.key] > 1 {
			v.conflict(duplicateSlotNumber)
			v.key = v.prefix + "e" + strconv.Itoa(v.element)
		}
	}
}

// addSASEvidence adds drives whose path address page 10 lists for the slot.
// Kernel component links are not used with SES: the kernel builds them from
// the same page 10, walking it strictly in element order and keeping stale
// addresses for INVALID descriptors, so they could only repeat or corrupt
// this evidence.
func (v *linuxSlotView) addSASEvidence(drives *linuxDrives) {
	for _, address := range v.slot.GetSasAddresses() {
		for _, drive := range drives.bySAS[address] {
			v.add(drive, v1.SlotJoin_SLOT_JOIN_SAS_ADDRESS)
		}
	}
}

func sesSlot(s *ses.Slot) *v1.DriveSlot {
	slot := &v1.DriveSlot{
		ElementIndex: new(s.ElementIndex), Status: elementStatus(s.Status),
		Identify: new(s.Identify), FaultSensed: new(s.FaultSensed), FaultRequested: new(s.FaultRequested),
		PredictedFailure: new(s.PredictedFailure), DeviceOff: new(s.DeviceOff),
		SasAddresses:   slices.Clone(s.SASAddresses),
		SubenclosureId: new(uint32(s.Subenclosure)), ElementType: new(uint32(s.ElementType)),
	}
	if s.HasSlotNumber {
		slot.SlotNumber, slot.SlotNumberSource = new(s.SlotNumber), v1.SlotNumberSource_SLOT_NUMBER_SOURCE_SES
	}
	if s.Descriptor != "" {
		slot.Label = new(s.Descriptor)
	}
	return slot
}

func elementStatus(code byte) v1.ElementStatus {
	if code > ses.StatusNoAccess {
		return v1.ElementStatus_ELEMENT_STATUS_RESERVED
	}
	return v1.ElementStatus(code + 1)
}

// linuxEnclosureGroup is one enclosure: merged processors and their slots,
// listed on one number scale.
type linuxEnclosureGroup struct {
	enclosure *v1.Enclosure
	id        string
	members   []int
	views     []*linuxSlotView
	ids       []uint64 // logical identifiers first, then firmware identifiers
	scale     v1.SlotNumberSource
	multiType bool
}

// assembleEnclosures merges processors into enclosures and lists each
// enclosure's slots on one scale: SES slots when a processor was read, else
// kernel and HBA numbers (passiveSlots). It then applies the join rule.
func assembleEnclosures(
	processors []*linuxProcessor, drives *linuxDrives, proof occupancyProof, m *v1.Metadata,
) ([]*v1.Record, []*v1.Record) {
	views := make([][]*linuxSlotView, len(processors))
	for i, p := range processors {
		views[i] = p.views(drives)
	}
	baysOf := firmwareBaysByDrive(drives)
	proof.passthrough = passthroughDrives(drives)
	used := map[string]bool{}
	memberSets := groupProcessors(processors, views)
	groups := make([]*linuxEnclosureGroup, 0, len(memberSets))
	for _, members := range memberSets {
		g := buildEnclosureGroup(processors, members, used)
		var all []*linuxSlotView
		for _, i := range members.members {
			all = append(all, views[i]...)
		}
		if len(all) == 0 {
			g.passiveSlots(processors, drives, baysOf)
		} else {
			g.scale = v1.SlotNumberSource_SLOT_NUMBER_SOURCE_SES
			alignViews(all)
			g.views = mergeSlotViews(all)
			g.markAllProcesses(processors)
			g.firmwareContradictions(baysOf)
		}
		groups = append(groups, g)
	}
	groups = append(groups, firmwareOnlyGroups(groups, drives)...)
	var all []*linuxSlotView
	for _, g := range groups {
		suffix := strings.TrimPrefix(g.id, enclosureRecordPrefix)
		g.enclosure.SlotNumberSource = g.scale
		for _, v := range g.views {
			v.id = slotRecordPrefix + suffix + "/" + v.key
			v.slot.EnclosureId = g.id
			g.enclosure.SlotCount++
		}
		all = append(all, g.views...)
	}
	applyJoinRule(all, proof)
	enclosures := make([]*v1.Record, 0, len(groups))
	slots := make([]*v1.Record, 0, len(all))
	for _, g := range groups {
		enclosures = append(enclosures, &v1.Record{Id: g.id, Value: &v1.Record_Enclosure{Enclosure: g.enclosure}})
		for _, v := range g.views {
			slots = append(slots, &v1.Record{Id: v.id, Value: &v1.Record_DriveSlot{DriveSlot: v.slot}})
		}
	}
	if len(slots) != 0 && len(drives.records) == 0 {
		limitation(m, "no physical drive identity is visible for enclosure slots")
	}
	return enclosures, slots
}

// markAllProcesses records whether every enclosure services process that
// page 1 counts was read completely, with page 10, in this collection. Only
// then can the slot's addresses cover every path to its drive.
func (g *linuxEnclosureGroup) markAllProcesses(processors []*linuxProcessor) {
	need, anyRead := 0, false
	read := map[uint8]bool{}
	for _, i := range g.members {
		p := processors[i]
		if p.config == nil {
			continue
		}
		need = max(need, int(p.config.Processes))
		if p.additional {
			anyRead = true
			if p.config.RelativeID != 0 {
				read[p.config.RelativeID] = true
			}
		}
	}
	complete := need == 1 && anyRead || need > 1 && len(read) >= need
	for _, v := range g.views {
		v.allProcesses = complete
	}
}

// applyJoinRule is the only place where a slot names a drive. A slot names a
// drive only if at least one strong piece of evidence (SES SAS address,
// kernel component link, HBA firmware enclosure and bay) points to exactly
// one drive, that drive is named by evidence in exactly one slot, and no
// other evidence contradicts. Evidence reaches a view only when its origin is
// proven independent or its mapping is proven: kernel links need a decoded
// page 10 that proves the kernel's walk (addEvidence), firmware bays need
// drives that prove the numbering equal (firmwareUse). Otherwise drive_key
// stays empty, the occupancy is unspecified, and a conflict names every
// candidate.
func applyJoinRule(views []*linuxSlotView, proof occupancyProof) {
	slotsOf := map[*v1.PhysicalDrive][]string{}
	for _, v := range views {
		for _, drive := range v.drives() {
			slotsOf[drive] = append(slotsOf[drive], v.id)
		}
	}
	named := map[*v1.PhysicalDrive]bool{}
	for _, v := range views {
		drives := v.drives()
		switch {
		case len(drives) > 1:
			severalDrives(v, drives)
		case len(drives) == 1:
			contradictions(v, drives[0], slotsOf[drives[0]])
		}
		slot := v.slot
		slot.DriveKey, slot.Join, slot.OccupancyReason = nil, v1.SlotJoin_SLOT_JOIN_UNSPECIFIED, nil
		if len(drives) == 1 && len(slot.GetConflicts()) == 0 {
			slot.DriveKey = new(drives[0].GetDrive().GetKey())
			slot.Join = strongestJoin(v.candidates)
			slot.Occupancy = v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED
			named[drives[0]] = true
		}
	}
	for _, v := range views {
		if v.slot.DriveKey == nil {
			v.slot.Occupancy, v.slot.OccupancyReason = unnamedOccupancy(v, proof, named)
		}
	}
}

// severalDrives records a conflict naming every candidate drive.
func severalDrives(v *linuxSlotView, drives []*v1.PhysicalDrive) {
	keys := make([]string, 0, len(drives))
	for _, drive := range drives {
		keys = append(keys, drive.GetDrive().GetKey())
	}
	slices.Sort(keys)
	text := "slot evidence names several drives: "
	if sharePortAddresses(drives) {
		// Several logical units behind one port, such as a multi-actuator drive.
		text = "several logical units share this slot's SAS address: "
	}
	v.conflict(text + strings.Join(keys, ", "))
}

// sharePortAddresses reports drives whose paths have the same SAS addresses.
func sharePortAddresses(drives []*v1.PhysicalDrive) bool {
	addresses := func(d *v1.PhysicalDrive) []uint64 {
		var out []uint64
		for _, path := range d.GetPaths() {
			if path.SasAddress != nil && !slices.Contains(out, path.GetSasAddress()) {
				out = append(out, path.GetSasAddress())
			}
		}
		slices.Sort(out)
		return out
	}
	first := addresses(drives[0])
	if len(first) == 0 {
		return false
	}
	for _, d := range drives[1:] {
		if !slices.Equal(addresses(d), first) {
			return false
		}
	}
	return true
}

// contradictions records evidence that disagrees with the only candidate.
func contradictions(v *linuxSlotView, drive *v1.PhysicalDrive, slots []string) {
	key := drive.GetDrive().GetKey()
	if len(slots) > 1 {
		sorted := slices.Sorted(slices.Values(slots))
		v.conflict("drive " + key + " is named by several slots: " + strings.Join(sorted, ", "))
	}
	if v.status && v.slot.GetStatus() == v1.ElementStatus_ELEMENT_STATUS_NOT_INSTALLED {
		v.conflict("the enclosure reports no device installed, but evidence names drive " + key)
	}
	var addresses []uint64
	for _, path := range drive.GetPaths() {
		if path.SasAddress != nil {
			addresses = append(addresses, path.GetSasAddress())
		}
	}
	if len(addresses) != 0 && len(v.slot.GetSasAddresses()) != 0 &&
		!slices.ContainsFunc(v.slot.GetSasAddresses(), func(a uint64) bool { return slices.Contains(addresses, a) }) {
		v.conflict("the slot's SAS addresses do not belong to drive " + key)
	}
}

// strongestJoin names the evidence that named the drive. Kernel links name a
// drive only together with an agreeing HBA bay.
func strongestJoin(candidates []slotCandidate) v1.SlotJoin {
	has := func(join v1.SlotJoin) bool {
		return slices.ContainsFunc(candidates, func(c slotCandidate) bool { return c.join == join })
	}
	switch {
	case has(v1.SlotJoin_SLOT_JOIN_SAS_ADDRESS):
		return v1.SlotJoin_SLOT_JOIN_SAS_ADDRESS
	case has(v1.SlotJoin_SLOT_JOIN_KERNEL_LINK):
		return v1.SlotJoin_SLOT_JOIN_KERNEL_LINK_AND_FIRMWARE_BAY
	default:
		return v1.SlotJoin_SLOT_JOIN_FIRMWARE_BAY
	}
}

// unnamedOccupancy claims NO_OS_DEVICE only with proof: a complete block
// scan, a complete SAS device list, an installed SAS element whose every port
// address is known, and no OS device with any of them. The proof covers
// this host only: another host may present the drive.
func unnamedOccupancy(
	v *linuxSlotView, proof occupancyProof, named map[*v1.PhysicalDrive]bool,
) (v1.SlotOccupancy, *string) {
	slot := v.slot
	unspecified := func(reason string) (v1.SlotOccupancy, *string) {
		return v1.SlotOccupancy_SLOT_OCCUPANCY_UNSPECIFIED, new(reason)
	}
	presented := slices.ContainsFunc(slot.GetSasAddresses(), func(a uint64) bool { return proof.sasPresent[a] })
	switch {
	case len(slot.GetConflicts()) != 0:
		return unspecified(reasonConflict)
	case !v.status:
		return unspecified(reasonNoStatus)
	case slot.GetStatus() == v1.ElementStatus_ELEMENT_STATUS_NOT_INSTALLED:
		return v1.SlotOccupancy_SLOT_OCCUPANCY_EMPTY, nil
	case !installedStatus(slot.GetStatus()):
		return unspecified(reasonStatus)
	case presented:
		return unspecified(reasonPresent)
	case v.raid && !proof.passthroughPlaced(v, named):
		return unspecified(reasonPassthrough) // A passthrough drive may be the device in this slot.
	case v.raid:
		return v1.SlotOccupancy_SLOT_OCCUPANCY_HIDDEN_BY_CONTROLLER, nil
	case len(slot.GetSasAddresses()) == 0:
		return unspecified(reasonNoAddress)
	case len(slot.GetSasAddresses()) < v.phys:
		return unspecified(reasonPartialAddress) // Another port may be the path this host uses.
	case !v.allProcesses:
		return unspecified(reasonProcesses) // An unread IOM may list the port this host uses.
	case !proof.blockComplete:
		return unspecified(reasonBlockScan)
	case proof.sasPresent == nil:
		return unspecified(reasonSASList)
	default:
		return v1.SlotOccupancy_SLOT_OCCUPANCY_NO_OS_DEVICE, nil
	}
}

// installedStatus reports element status codes that mean a device is installed.
func installedStatus(status v1.ElementStatus) bool {
	return status == v1.ElementStatus_ELEMENT_STATUS_OK || status == v1.ElementStatus_ELEMENT_STATUS_CRITICAL ||
		status == v1.ElementStatus_ELEMENT_STATUS_NONCRITICAL || status == v1.ElementStatus_ELEMENT_STATUS_UNRECOVERABLE ||
		status == v1.ElementStatus_ELEMENT_STATUS_NOT_AVAILABLE
}

type linuxProcessorGroup struct {
	members   []int
	evidence  []string
	conflicts []string
}

// groupProcessors joins processors of one enclosure: an equal identifier with
// a compatible product, or at least two shared WWN drives, and in both cases
// no contradicting slot evidence.
func groupProcessors(processors []*linuxProcessor, views [][]*linuxSlotView) []linuxProcessorGroup {
	parent := make([]int, len(processors))
	evidence := make([][]string, len(processors))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	for i := range processors {
		for j := i + 1; j < len(processors); j++ {
			reason := mergeReason(processors[i], processors[j], views[i], views[j])
			switch reason {
			case "":
			case conflictingProductReason, contradictingSlotsReason:
				evidence[i] = appendUnique(evidence[i], reason)
				evidence[j] = appendUnique(evidence[j], reason)
			default:
				evidence[i] = appendUnique(evidence[i], reason)
				parent[find(j)] = find(i)
			}
		}
	}
	at := map[int]int{}
	var groups []linuxProcessorGroup
	for i := range processors {
		root := find(i)
		index, ok := at[root]
		if !ok {
			index, at[root] = len(groups), len(groups)
			groups = append(groups, linuxProcessorGroup{})
		}
		group := &groups[index]
		group.members = append(group.members, i)
		for _, reason := range evidence[i] {
			if reason == conflictingProductReason || reason == contradictingSlotsReason {
				group.conflicts = appendUnique(group.conflicts, reason)
			} else {
				group.evidence = appendUnique(group.evidence, reason)
			}
		}
		slices.Sort(group.evidence)
	}
	return groups
}

// mergeReason returns a merge reason, a refusal reason, or "".
func mergeReason(a, b *linuxProcessor, av, bv []*linuxSlotView) string {
	if id := a.primaryID(); id != 0 && id == b.primaryID() {
		pa, pb := a.identity(), b.identity()
		switch {
		case pa != "" && pb != "" && pa != pb:
			return conflictingProductReason
		case contradictingViews(a, b, av, bv):
			return contradictingSlotsReason
		default:
			return "equal enclosure logical identifier"
		}
	}
	shared := map[*v1.PhysicalDrive]bool{}
	for _, v := range av {
		for _, drive := range v.drives() {
			if drive.GetDrive().GetStrength() == v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_WWN {
				shared[drive] = false
			}
		}
	}
	count := 0
	for _, v := range bv {
		for _, drive := range v.drives() {
			if seen, ok := shared[drive]; ok && !seen {
				shared[drive] = true
				count++
			}
		}
	}
	if count >= linuxSharedDriveMin && !contradictingViews(a, b, av, bv) {
		return "processors share at least two drives"
	}
	return ""
}

// contradictingViews reports slots for which two processors name different
// known drives. Disjoint SAS addresses alone are no contradiction: each IOM
// may report only its own port, and a dead path or failed drive names none.
// Views are paired by element index when the layouts are equal, else by key.
func contradictingViews(a, b *linuxProcessor, av, bv []*linuxSlotView) bool {
	byElement := a.config != nil && b.config != nil && a.config.Layout() == b.config.Layout()
	pair := func(v *linuxSlotView) string {
		if byElement && v.element >= 0 {
			return "e" + strconv.Itoa(v.element)
		}
		return v.key
	}
	index := make(map[string]*linuxSlotView, len(av))
	for _, v := range av {
		index[pair(v)] = v
	}
	for _, y := range bv {
		x := index[pair(y)]
		if x == nil {
			continue
		}
		dx, dy := x.drives(), y.drives()
		sharesDrive := slices.ContainsFunc(dx, func(d *v1.PhysicalDrive) bool { return slices.Contains(dy, d) })
		if len(dx) != 0 && len(dy) != 0 && !sharesDrive {
			return true
		}
	}
	return false
}

// primaryID is the logical identifier, or the processor end device's
// firmware enclosure identifier when the logical identifier is unknown.
func (p *linuxProcessor) primaryID() uint64 {
	if id := p.proc.GetLogicalIdentifier(); id != 0 {
		return id
	}
	return p.proc.GetFirmwareEnclosureIdentifier()
}

// identity is the vendor and product of the enclosure, preferring page 1.
func (p *linuxProcessor) identity() string {
	if p.config != nil && p.config.Product != "" {
		return p.config.Vendor + "\x00" + p.config.Product
	}
	if p.product == nil {
		return ""
	}
	vendor := ""
	if p.vendor != nil {
		vendor = *p.vendor
	}
	return vendor + "\x00" + *p.product
}

func buildEnclosureGroup(
	processors []*linuxProcessor, group linuxProcessorGroup, used map[string]bool,
) *linuxEnclosureGroup {
	members := group.members
	slices.SortFunc(members, func(a, b int) int {
		return cmp.Compare(processors[a].proc.GetScsiAddress(), processors[b].proc.GetScsiAddress())
	})
	g := &linuxEnclosureGroup{members: members, enclosure: &v1.Enclosure{
		MergeEvidence: group.evidence, Conflicts: group.conflicts,
	}}
	var logical, firmware []uint64
	for _, i := range members {
		p := processors[i]
		g.enclosure.Processors = append(g.enclosure.GetProcessors(), p.proc)
		if id := p.proc.GetLogicalIdentifier(); id != 0 && !slices.Contains(logical, id) {
			logical = append(logical, id)
		}
		if id := p.proc.GetFirmwareEnclosureIdentifier(); id != 0 && !slices.Contains(firmware, id) {
			firmware = append(firmware, id)
		}
		g.multiType = g.multiType || p.config != nil && p.config.SlotTypes() > 1
		if g.enclosure.Product == nil && p.config != nil && p.config.Product != "" {
			g.enclosure.Vendor, g.enclosure.Product = optionalText(p.config.Vendor), optionalText(p.config.Product)
			g.enclosure.Revision = optionalText(p.config.Revision)
		}
	}
	if g.enclosure.Product == nil {
		first := processors[members[0]]
		g.enclosure.Vendor, g.enclosure.Product, g.enclosure.Revision = first.vendor, first.product, first.revision
	}
	slices.Sort(logical)
	slices.Sort(firmware)
	primary := logical
	if len(primary) == 0 {
		primary = firmware
	}
	if len(primary) == 1 {
		g.enclosure.LogicalIdentifier = new(primary[0])
	}
	g.ids = append(slices.Clone(logical), firmware...)
	suffix := "scsi-" + processors[members[0]].proc.GetScsiAddress()
	if len(primary) != 0 {
		suffix = strconv.FormatUint(primary[0], 16)
	}
	g.id = enclosureRecordPrefix + suffix
	if used[g.id] {
		g.id += "@scsi-" + processors[members[0]].proc.GetScsiAddress()
	}
	used[g.id] = true
	return g
}

// alignViews gives a view without a slot number the number another processor
// of the same enclosure reports for the same element of an equal layout.
func alignViews(views []*linuxSlotView) {
	byElement, ambiguous := numberedElements(views)
	for _, v := range views {
		k := v.elementKey()
		if k == "" {
			continue
		}
		if ambiguous[k] {
			v.conflict("processors report different slot numbers for this element")
			continue
		}
		n, ok := byElement[k]
		if !ok || v.slot.SlotNumber != nil {
			continue
		}
		v.key, v.slot.SlotNumber = n.key, new(n.number)
		v.slot.SlotNumberSource = v1.SlotNumberSource_SLOT_NUMBER_SOURCE_SES
	}
}

type numberedElement struct {
	key    string
	number uint32
}

// numberedElements maps each numbered element to its key and slot number,
// and reports elements whose processors disagree.
func numberedElements(views []*linuxSlotView) (map[string]numberedElement, map[string]bool) {
	byElement := map[string]numberedElement{}
	ambiguous := map[string]bool{}
	for _, v := range views {
		k := v.elementKey()
		if k == "" || v.slot.SlotNumber == nil {
			continue
		}
		if old, ok := byElement[k]; ok && old.key != v.key {
			ambiguous[k] = true
		}
		byElement[k] = numberedElement{v.key, v.slot.GetSlotNumber()}
	}
	return byElement, ambiguous
}

// elementKey names an SES element by its processor's layout and index, so
// equal layouts of one enclosure align; kernel-only views have none.
func (v *linuxSlotView) elementKey() string {
	if v.element < 0 || v.proc == nil || v.proc.config == nil {
		return ""
	}
	return v.proc.config.Layout() + "/" + strconv.Itoa(v.element)
}

// mergeSlotViews combines every processor's view of each slot of one
// enclosure. Two elements of one processor are never merged.
func mergeSlotViews(views []*linuxSlotView) []*linuxSlotView {
	byKey := map[string]*linuxSlotView{}
	var merged []*linuxSlotView
	for _, v := range views {
		current := byKey[v.key]
		if current != nil && slices.Contains(current.procs, v.proc) {
			current.conflict(duplicateProcessorKey)
			v.conflict(duplicateProcessorKey)
			v.key = v.prefix + "e" + strconv.Itoa(v.element)
			current = byKey[v.key]
		}
		if current == nil {
			byKey[v.key] = v
			merged = append(merged, v)
			continue
		}
		mergeSlotView(current, v)
	}
	slices.SortFunc(merged, func(a, b *linuxSlotView) int { return cmp.Compare(a.key, b.key) })
	return merged
}

func mergeSlotView(current, other *linuxSlotView) {
	current.procs = append(current.procs, other.proc)
	current.phys = max(current.phys, other.phys)
	slot := current.slot
	if !current.status && other.status {
		// Prefer SES status; keep this view's number, label and conflicts.
		keep := other.slot
		keep.Conflicts = append(slices.Clone(slot.GetConflicts()), keep.GetConflicts()...)
		if slot.Label != nil {
			keep.Label = slot.Label
		}
		current.slot, current.status, current.raid, current.element = keep, true, other.raid, other.element
		slot = keep
	} else {
		if slot.Label == nil {
			slot.Label = other.slot.Label
		}
		if other.status && slot.GetStatus() != other.slot.GetStatus() {
			current.conflict("processors report different element status")
		}
		for _, conflict := range other.slot.GetConflicts() {
			current.conflict(conflict)
		}
	}
	for _, address := range other.slot.GetSasAddresses() {
		if !slices.Contains(slot.GetSasAddresses(), address) && len(slot.GetSasAddresses()) < maxMergedSlotAddresses {
			slot.SasAddresses = append(slot.GetSasAddresses(), address)
		}
	}
	for _, c := range other.candidates {
		current.add(c.drive, c.join)
	}
}

// minFirmwareConfirmations is the number of drives in different bays that
// must show HBA bay equal to SES slot number before a disagreeing drive is
// reported. One is not enough: numbering from the other end agrees in the
// middle bay.
const minFirmwareConfirmations = 2

// firmwareBay is an HBA firmware enclosure identifier and bay of a drive path.
type firmwareBay struct {
	enclosure uint64
	bay       uint32
}

func compareBay(a, b firmwareBay) int {
	if order := cmp.Compare(a.enclosure, b.enclosure); order != 0 {
		return order
	}
	return cmp.Compare(a.bay, b.bay)
}

func firmwareBaysByDrive(drives *linuxDrives) map[*v1.PhysicalDrive][]firmwareBay {
	baysOf := map[*v1.PhysicalDrive][]firmwareBay{}
	for _, at := range slices.SortedFunc(maps.Keys(drives.byBay), compareBay) {
		for _, drive := range drives.byBay[at] {
			baysOf[drive] = append(baysOf[drive], at)
		}
	}
	return baysOf
}

// firmwareContradictions compares HBA bays with SES slot numbers. Firmware
// numbers never name a drive in an SES slot: agreement elsewhere proves
// nothing about a bay that only the firmware places. When at least two
// drives agree, a drive whose bay differs is a contradiction.
func (g *linuxEnclosureGroup) firmwareContradictions(baysOf map[*v1.PhysicalDrive][]firmwareBay) {
	if g.multiType {
		return // Bay numbers cannot be mapped to several slot types.
	}
	agree := map[uint32]bool{}
	type disagreement struct {
		v   *linuxSlotView
		bay uint32
	}
	var disagree []disagreement
	for _, v := range g.views {
		drives := v.drives()
		if v.slot.SlotNumber == nil || len(drives) != 1 {
			continue
		}
		for _, at := range baysOf[drives[0]] {
			switch {
			case !slices.Contains(g.ids, at.enclosure):
			case at.bay == v.slot.GetSlotNumber():
				agree[at.bay] = true
			default:
				disagree = append(disagree, disagreement{v, at.bay})
			}
		}
	}
	if len(agree) < minFirmwareConfirmations || len(disagree) == 0 {
		return
	}
	g.enclosure.Conflicts = appendUnique(g.enclosure.GetConflicts(), firmwareDisagreesWithSES)
	for _, d := range disagree {
		d.v.conflict("HBA firmware places drive " + d.v.drives()[0].GetDrive().GetKey() + " in bay " +
			strconv.FormatUint(uint64(d.bay), 10))
	}
}

// firmwareOnlyGroups lists enclosures known only from HBA firmware bays of
// drives that no listed enclosure owns or names. Only bays that hold a drive
// are listed, on the HBA's numbering.
func firmwareOnlyGroups(groups []*linuxEnclosureGroup, drives *linuxDrives) []*linuxEnclosureGroup {
	placed := map[*v1.PhysicalDrive]bool{}
	owned := map[uint64]bool{}
	for _, g := range groups {
		for _, v := range g.views {
			for _, drive := range v.drives() {
				placed[drive] = true
			}
		}
		for _, id := range g.ids {
			owned[id] = true
		}
	}
	firmwareOnly := map[uint64]*linuxEnclosureGroup{}
	for _, at := range slices.SortedFunc(maps.Keys(drives.byBay), compareBay) {
		if owned[at.enclosure] {
			continue
		}
		unplaced := slices.DeleteFunc(
			slices.Clone(drives.byBay[at]),
			func(d *v1.PhysicalDrive) bool { return placed[d] },
		)
		if len(unplaced) == 0 {
			continue
		}
		g := firmwareOnly[at.enclosure]
		if g == nil {
			g = firmwareOnlyGroup(at.enclosure)
			firmwareOnly[at.enclosure] = g
		}
		g.firmwareView(at.bay, v1.SlotNumberSource_SLOT_NUMBER_SOURCE_FIRMWARE).addAll(unplaced,
			v1.SlotJoin_SLOT_JOIN_FIRMWARE_BAY)
	}
	out := make([]*linuxEnclosureGroup, 0, len(firmwareOnly))
	for _, id := range slices.Sorted(maps.Keys(firmwareOnly)) {
		out = append(out, firmwareOnly[id])
	}
	return out
}

// firmwareOnlyGroup is an enclosure known only from drive firmware. No
// processor group owns the identifier, so the record id is unused.
func firmwareOnlyGroup(id uint64) *linuxEnclosureGroup {
	return &linuxEnclosureGroup{id: enclosureRecordPrefix + strconv.FormatUint(id, 16), ids: []uint64{id},
		scale:     v1.SlotNumberSource_SLOT_NUMBER_SOURCE_FIRMWARE,
		enclosure: &v1.Enclosure{LogicalIdentifier: new(id), MergeEvidence: []string{firmwareOnlyEvidence}}}
}

// firmwareView returns the "b" (HBA numbering) slot of a bay, adding it.
func (g *linuxEnclosureGroup) firmwareView(bay uint32, source v1.SlotNumberSource) *linuxSlotView {
	return g.numberedView("b", bay, source)
}

// numberedView returns the slot with key prefix and number, adding it.
func (g *linuxEnclosureGroup) numberedView(prefix string, number uint32, source v1.SlotNumberSource) *linuxSlotView {
	key := prefix + strconv.FormatUint(uint64(number), 10)
	for _, v := range g.views {
		if v.key == key {
			return v
		}
	}
	v := &linuxSlotView{key: key, element: -1, slot: &v1.DriveSlot{SlotNumber: new(number), SlotNumberSource: source}}
	g.views = append(g.views, v)
	return v
}

func (v *linuxSlotView) addAll(drives []*v1.PhysicalDrive, join v1.SlotJoin) {
	for _, drive := range drives {
		v.add(drive, join)
	}
}
