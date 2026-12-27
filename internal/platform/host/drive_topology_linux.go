//go:build linux

package host

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	driveRecordPrefix     = "drive/"
	enclosureRecordPrefix = "enclosure/"
	slotRecordPrefix      = "slot/"
	multipathUUIDPrefix   = "mpath-"
	// sesReserve keeps time to assemble records after SES reads stop.
	sesReserve = 500 * time.Millisecond
)

// driveCollector owns the native roots and the SES transport of one probe.
// Without a transport the collector is passive: it sends no command to any
// device and reads no attribute whose read makes the kernel send one.
type driveCollector struct {
	roots       linuxRoots
	ses         sesOpener
	busy        *processorGate
	numbering   *slotNumberCache
	deviceLimit int
}

func newDriveCollector(roots linuxRoots, opener sesOpener) *driveCollector {
	return &driveCollector{
		roots: roots, ses: opener, busy: newProcessorGate(),
		numbering:   &slotNumberCache{entries: map[uint64]slotNumbering{}},
		deviceLimit: linuxTopologyDevices,
	}
}

// DriveTopology returns the opt-in block topology, drive, enclosure and slot
// probe. enclosureQueries grants SES commands to enclosure processors.
func DriveTopology(enclosureQueries bool) extension.Probe {
	var opener sesOpener
	if enclosureQueries {
		opener = nativeSES{}
	}
	return devicedetails.DriveTopology(newDriveCollector(nativeLinuxRoots(), opener).collect, enclosureQueries)
}

func (c *driveCollector) collect(ctx context.Context, b *v1.Batch) error {
	m := b.GetMetadata()
	collectIdentity(ctx, m)
	topology, err := readLinuxBlockTopology(
		ctx,
		b,
		c.roots,
		linuxBlockScan{limit: c.deviceLimit, topology: true},
	)
	if err != nil {
		return err
	}
	proof := occupancyProof{blockComplete: m.GetEnumerationComplete()}
	known := make(map[string]bool, len(topology.nodes))
	for _, node := range topology.nodes {
		known[node.disk.GetName()] = true
	}
	links := readLinuxDevLinks(ctx, c.roots, known, m)
	var paths []*linuxDrivePath
	for _, node := range topology.nodes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		disk := node.disk
		disk.ByPath = optionalText(links.byPath[disk.GetName()])
		disk.MdName = optionalText(links.md[disk.GetName()])
		disk.ZvolName = optionalText(links.zvol[disk.GetName()])
		if path := readLinuxDrivePath(c.roots, node, &links); path != nil {
			paths = append(paths, path)
		} else if disk.RaidController != nil {
			limitation(m, "drives behind RAID controllers are hidden; only logical volumes are visible")
		}
	}
	drives := mergeLinuxDrives(paths, &topology)
	sesCtx, cancel := sesContext(ctx)
	processors := c.readProcessors(sesCtx, m)
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	proof.sasPresent = readSASPresent(c.roots, m)
	enclosures, slots := assembleEnclosures(processors, drives, proof, m)
	b.Records = budgetTopologyRecords(enclosures, slots, drives.records, b.GetRecords(), m)
	sortRecords(b)
	return nil
}

// sesContext ends SES reads early enough to return the sysfs result.
func sesContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, deadline.Add(-sesReserve))
	}
	return context.WithCancel(ctx)
}

// linuxDrives is the merged drive set with join indexes. Address and bay
// indexes keep every claimant: a key claimed by two drives proves neither.
type linuxDrives struct {
	records  []*v1.Record
	byDevice map[string]*v1.PhysicalDrive // SCSI device realpath
	bySAS    map[uint64][]*v1.PhysicalDrive
	byBay    map[firmwareBay][]*v1.PhysicalDrive
}

type linuxDriveGroup struct {
	paths     []*linuxDrivePath
	conflicts []string
}

// mergeLinuxDrives merges the paths of one drive. A WWN proves one drive; a
// serial number merges paths only when one multipath device holds them.
// Paths that share a WWN but report different serial numbers are not merged,
// and a key that still names more than one group falls back to path keys.
func mergeLinuxDrives(paths []*linuxDrivePath, topology *linuxBlockTopology) *linuxDrives {
	multipath := multipathHolders(topology)
	byKey := map[string]*linuxDriveGroup{}
	var groups []*linuxDriveGroup
	for _, path := range paths {
		key := path.ref.GetKey()
		switch {
		case path.group != "":
			key = path.group
		case path.ref.Wwn == nil && path.ref.Serial != nil:
			// Without a WWN, only a shared multipath device corroborates a serial.
			key = "\x00\x00" + path.path.GetBlockDevice()
			if mp := multipath[path.path.GetBlockDevice()]; mp != "" {
				key = "\x00" + mp + "\x00" + path.ref.GetKey()
			}
		}
		group := byKey[key]
		if group == nil {
			group = &linuxDriveGroup{}
			byKey[key] = group
			groups = append(groups, group)
		}
		group.paths = append(group.paths, path)
	}
	split := make([]*linuxDriveGroup, 0, len(groups))
	for _, group := range groups {
		split = append(split, splitBySerial(group)...)
	}
	owners := map[string]int{}
	for _, group := range split {
		owners[group.paths[0].ref.GetKey()]++
	}
	out := &linuxDrives{
		byDevice: map[string]*v1.PhysicalDrive{}, bySAS: map[uint64][]*v1.PhysicalDrive{},
		byBay: map[firmwareBay][]*v1.PhysicalDrive{},
	}
	for _, group := range split {
		if owners[group.paths[0].ref.GetKey()] == 1 {
			out.add(group, multipath)
			continue
		}
		for _, path := range group.paths {
			pathKey(path.ref, path.path)
			out.add(&linuxDriveGroup{
				paths:     []*linuxDrivePath{path},
				conflicts: append(slices.Clone(group.conflicts), "another drive reports the same identity"),
			}, multipath)
		}
	}
	return out
}

// splitBySerial separates paths whose WWNs match but whose serials differ.
func splitBySerial(group *linuxDriveGroup) []*linuxDriveGroup {
	if len(group.paths) <= 1 || group.paths[0].ref.Wwn == nil {
		return []*linuxDriveGroup{group}
	}
	bySerial := map[string]*linuxDriveGroup{}
	var out []*linuxDriveGroup
	for _, path := range group.paths {
		serial := path.ref.GetSerial()
		if bySerial[serial] == nil {
			bySerial[serial] = &linuxDriveGroup{}
			out = append(out, bySerial[serial])
		}
		bySerial[serial].paths = append(bySerial[serial].paths, path)
	}
	delete(bySerial, "")
	if len(bySerial) <= 1 {
		return []*linuxDriveGroup{group} // At most one known serial: the WWN stands.
	}
	for _, part := range out {
		part.conflicts = []string{"paths share a WWN but report different serial numbers"}
		for _, path := range part.paths {
			path.ref.Wwn = nil
			if path.ref.Serial == nil {
				pathKey(path.ref, path.path)
				continue
			}
			path.ref.Key = serialKey(path.ref)
			path.ref.Strength = v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_SERIAL
		}
	}
	return out
}

func multipathHolders(topology *linuxBlockTopology) map[string]string {
	multipath := map[string]bool{}
	for _, node := range topology.nodes {
		if strings.HasPrefix(node.disk.GetDeviceMapperUuid(), multipathUUIDPrefix) {
			multipath[node.disk.GetName()] = true
		}
	}
	holders := map[string]string{}
	for _, node := range topology.nodes {
		for _, holder := range node.disk.GetHolders() {
			if multipath[holder] {
				holders[node.disk.GetName()] = holder
			}
		}
	}
	return holders
}

// add records one merged drive. Every disk record owns a copy of the merged
// identity so the join key is identical on both sides.
func (d *linuxDrives) add(group *linuxDriveGroup, multipath map[string]string) {
	slices.SortFunc(group.paths, func(a, b *linuxDrivePath) int {
		return cmp.Compare(a.path.GetBlockDevice(), b.path.GetBlockDevice())
	})
	ref := proto.CloneOf(group.paths[0].ref)
	drive := &v1.PhysicalDrive{Drive: ref, IdentityConflicts: group.conflicts}
	for _, path := range group.paths {
		drive.Paths = append(drive.GetPaths(), path.path)
		if mp := multipath[path.path.GetBlockDevice()]; mp != "" && !slices.Contains(drive.GetMultipathDevices(), mp) {
			drive.MultipathDevices = append(drive.GetMultipathDevices(), mp)
		}
		if path.ref.GetModel() != ref.GetModel() || path.ref.GetVendor() != ref.GetVendor() {
			drive.IdentityConflicts = appendUnique(
				drive.GetIdentityConflicts(),
				"paths report different vendor or model",
			)
		}
		path.node.disk.Drive = proto.CloneOf(ref)
		if path.scsiDevice != "" {
			d.byDevice[path.scsiDevice] = drive
		}
		if address := path.path.GetSasAddress(); address != 0 && !slices.Contains(d.bySAS[address], drive) {
			d.bySAS[address] = append(d.bySAS[address], drive)
		}
		if id, bay := path.path.GetFirmwareEnclosureIdentifier(), path.path.FirmwareBay; id != 0 && bay != nil {
			at := firmwareBay{enclosure: id, bay: *bay}
			if !slices.Contains(d.byBay[at], drive) {
				d.byBay[at] = append(d.byBay[at], drive)
			}
		}
	}
	slices.Sort(drive.GetMultipathDevices())
	d.records = append(d.records, &v1.Record{
		Id: driveRecordPrefix + ref.GetKey(), Value: &v1.Record_PhysicalDrive{PhysicalDrive: drive},
	})
}

func appendUnique(values []string, value string) []string {
	if slices.Contains(values, value) {
		return values
	}
	return append(values, value)
}

// budgetTopologyRecords keeps the reply within record and byte bounds. It
// prefers enclosures, then each slot together with the drive it names, then
// other drives, then physical paths, then layers. No kept slot names a
// dropped drive.
func budgetTopologyRecords(enclosures, slots, drives, disks []*v1.Record, m *v1.Metadata) []*v1.Record {
	slices.SortStableFunc(disks, func(a, b *v1.Record) int {
		return compareBool(a.GetDiskDetails().GetDrive() == nil, b.GetDiskDetails().GetDrive() == nil)
	})
	byID := make(map[string]*v1.Record, len(drives))
	for _, record := range drives {
		byID[record.GetId()] = record
	}
	b := topologyBudget{out: make([]*v1.Record, 0, len(enclosures)+len(slots)+len(drives)+len(disks)),
		kept: map[string]bool{}}
	for _, record := range enclosures {
		if !b.add(record) {
			enumerationGap(m, "drive topology reached its response limit")
			return b.out
		}
	}
	for _, slot := range slots {
		group := []*v1.Record{slot}
		if key := slot.GetDriveSlot().GetDriveKey(); key != "" && !b.kept[driveRecordPrefix+key] {
			group = append(group, byID[driveRecordPrefix+key])
		}
		if !b.add(group...) {
			enumerationGap(m, "drive topology reached its response limit")
			return b.out
		}
	}
	for _, group := range [...][]*v1.Record{drives, disks} {
		for _, record := range group {
			if !b.kept[record.GetId()] && !b.add(record) {
				enumerationGap(m, "drive topology reached its response limit")
				return b.out
			}
		}
	}
	return b.out
}

type topologyBudget struct {
	out  []*v1.Record
	kept map[string]bool
	size int
}

// add keeps all records or none.
func (b *topologyBudget) add(records ...*v1.Record) bool {
	size := 0
	for _, record := range records {
		size += proto.Size(record)
	}
	if len(b.out)+len(records) > devicedetails.MaxTopologyRecords || b.size+size > devicedetails.MaxTopologyBytes {
		return false
	}
	b.size += size
	for _, record := range records {
		b.out = append(b.out, record)
		b.kept[record.GetId()] = true
	}
	return true
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	default:
		return -1
	}
}
