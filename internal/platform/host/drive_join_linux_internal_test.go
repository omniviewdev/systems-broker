//go:build linux

package host

import (
	"encoding/binary"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/internal/platform/ses"
)

// shelfDriveSpec is one drive behind a shelf host. bay < 0 means the HBA
// firmware reports no bay; component < 0 means no kernel component links it.
type shelfDriveSpec struct {
	name      string
	wwn       string
	address   uint64
	bay       int
	component int
}

type shelfSpec struct {
	driver     string // HBA driver; mpt3sas when empty
	host       int
	logicalID  uint64 // kernel enclosure id and SES logical identifier
	firmwareID uint64 // HBA firmware enclosure identifier of drives and processor
	components int    // kernel components with slots 0..components-1
	drives     []shelfDriveSpec
}

// addShelfHost adds one mpt3sas HBA with an expander, drives and an
// enclosure processor at target 24. It returns the generic node name.
func addShelfHost(f *sysfsFixture, spec shelfSpec) string {
	h := strconv.Itoa(spec.host)
	driver := spec.driver
	if driver == "" {
		driver = "mpt3sas"
	}
	host := f.scsiHost(f.pci("0000:00:02.0", "0000:"+strconv.FormatInt(int64(spec.host+16), 16)+":00.0"), spec.host,
		driver)
	expander := f.sasNode(host, "expander-"+h+":0", 0x500304800a000000+uint64(spec.host), nil)
	links := make([]string, spec.components)
	for i, drive := range spec.drives {
		attributes := map[string]string{}
		if spec.firmwareID != 0 && drive.bay >= 0 {
			attributes["enclosure_identifier"] = "0x" + strconv.FormatUint(spec.firmwareID, 16)
			attributes["bay_identifier"] = strconv.Itoa(drive.bay)
		}
		target := h + ":0:" + strconv.Itoa(i)
		end := f.sasNode(expander, "end_device-"+target, drive.address, attributes)
		device := f.scsiDevice(end, target+":0", 0, map[string]string{
			"vendor": "SEAGATE", "model": "ST12000NM0027", "wwid": drive.wwn, "state": "running",
		})
		f.block(device, drive.name, strconv.Itoa(spec.host+64)+":"+strconv.Itoa(16*i), 1000)
		if drive.component >= 0 {
			links[drive.component] = device
		}
	}
	components := make([]fixtureComponent, 0, spec.components)
	for slot, device := range links {
		components = append(
			components,
			fixtureComponent{name: "Slot " + strconv.Itoa(slot), slot: slot, device: device},
		)
	}
	attributes := map[string]string{"bay_identifier": "0"}
	if spec.firmwareID != 0 {
		attributes["enclosure_identifier"] = "0x" + strconv.FormatUint(spec.firmwareID, 16)
	}
	target := h + ":0:24"
	end := f.sasNode(expander, "end_device-"+target, 0x500304800a0000ff+uint64(spec.host)<<8, attributes)
	generic := "sg" + h
	f.processor(end, target+":0", generic, "21:"+h, spec.logicalID, components...)
	return generic
}

// sesSlotPages builds pages for one array slot type: status codes per slot and
// one SAS address per slot (0 = no descriptor phy).
func sesSlotPages(status []byte, addresses []uint64) map[ses.Page][]byte {
	elements := make([][4]byte, len(status))
	labels := make([]string, len(status))
	for i, code := range status {
		elements[i] = [4]byte{code}
		labels[i] = "Slot 0" + strconv.Itoa(i)
	}
	return sesPages(sesConfiguration(shelfID, len(status)), sesStatus(elements...), sesLabels(labels...),
		sesAdditional(addresses...))
}

func slotsOf(records map[string]*v1.Record) map[string]*v1.DriveSlot {
	out := map[string]*v1.DriveSlot{}
	for id, record := range records {
		if slot := record.GetDriveSlot(); slot != nil {
			out[id] = slot
		}
	}
	return out
}

// requireJoinRule checks the rule on every slot: a named drive is OCCUPIED,
// appears in no other slot, and an unnamed slot is never OCCUPIED.
func requireJoinRule(t *testing.T, records map[string]*v1.Record) {
	t.Helper()
	seen := map[string]string{}
	for id, slot := range slotsOf(records) {
		key := slot.GetDriveKey()
		if (key != "") != (slot.GetOccupancy() == v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED) {
			t.Fatalf("%s: drive %q with occupancy %v", id, key, slot.GetOccupancy())
		}
		if key == "" {
			continue
		}
		if other, ok := seen[key]; ok {
			t.Fatalf("drive %s is in slots %s and %s", key, other, id)
		}
		seen[key] = id
		if len(slot.GetConflicts()) != 0 {
			t.Fatalf("%s names a drive despite conflicts %v", id, slot.GetConflicts())
		}
		if records[driveRecordPrefix+key] == nil {
			t.Fatalf("%s names drive %s without a drive record", id, key)
		}
	}
}

func fourBayShelf(t *testing.T, removed bool) (*sysfsFixture, *fakeSES) {
	t.Helper()
	f := newSysfsFixture(t)
	drives := []shelfDriveSpec{
		{"sdb", "naa.5000c500a1b2c3e1", 0x5000c500a1b2c301, 0, 0},
		{"sdc", "naa.5000c500a1b2c3e2", 0x5000c500a1b2c302, 1, 1},
	}
	if !removed {
		drives = append(drives, shelfDriveSpec{"sdd", "naa.5000c500a1b2c3e4", 0x5000c500a1b2c304, 3, 3})
	}
	generic := addShelfHost(
		f,
		shelfSpec{host: 6, logicalID: shelfID, firmwareID: shelfID, components: 4, drives: drives},
	)
	fake := &fakeSES{pages: map[string]map[ses.Page][]byte{generic: sesSlotPages(
		[]byte{1, 1, 5, 1}, []uint64{0x5000c500a1b2c301, 0x5000c500a1b2c302, 0, 0x5000c500a1b2c304})}}
	return f, fake
}

func TestJoinRuleNoOSDeviceNeedsProof(t *testing.T) {
	t.Parallel()
	const failed = "slot/5003048001c0ffee/n3"
	t.Run("proven", func(t *testing.T) {
		t.Parallel()
		f, fake := fourBayShelf(t, true)
		records := collectFixture(t, f, fake)
		requireJoinRule(t, records)
		if slot := slotRecord(t, records, failed); slot.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_NO_OS_DEVICE {
			t.Fatalf("complete scans with an unseen SAS address prove a missing device: %v", slot)
		}
	})
	for name, mutate := range map[string]func(*sysfsFixture, *driveCollector){
		"block-scan-incomplete": func(_ *sysfsFixture, c *driveCollector) { c.deviceLimit = 1 },
		"no-sas-transport":      func(f *sysfsFixture, _ *driveCollector) { f.remove("sys/class/sas_device") },
		"end-device-present": func(f *sysfsFixture, _ *driveCollector) {
			// The drive's SCSI disk driver is unbound, but its SAS end device remains.
			f.sasNode("sys/devices/pci0000:00/0000:00:02.0/0000:16:00.0/host6/port-6:0/expander-6:0",
				"end_device-6:0:9", 0x5000c500a1b2c304, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, fake := fourBayShelf(t, true)
			c := newDriveCollector(f.roots(), fake)
			mutate(f, c)
			batch := collectFixtureBatch(t, c, time.Second)
			for _, record := range batch.GetRecords() {
				slot := record.GetDriveSlot()
				if slot.GetOccupancy() == v1.SlotOccupancy_SLOT_OCCUPANCY_NO_OS_DEVICE {
					t.Fatalf("%s: unproven NO_OS_DEVICE: %v", record.GetId(), slot)
				}
				if record.GetId() == failed && (slot.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_UNSPECIFIED ||
					slot.GetOccupancyReason() == "") {
					t.Fatalf("unproven slot needs a reason: %v", slot)
				}
			}
		})
	}
}

func TestJoinRuleKernelLinkAndAddressDisagree(t *testing.T) {
	t.Parallel()
	f, fake := fourBayShelf(t, false)
	// Slot 0 reports slot 1's drive address; the kernel links slot 0 to sdb.
	fake.pages["sg6"] = sesSlotPages([]byte{1, 1, 5, 1},
		[]uint64{0x5000c500a1b2c302, 0x5000c500a1b2c302, 0, 0x5000c500a1b2c304})
	records := collectFixture(t, f, fake)
	requireJoinRule(t, records)
	for _, id := range []string{"slot/5003048001c0ffee/n0", "slot/5003048001c0ffee/n1"} {
		slot := slotRecord(t, records, id)
		if slot.DriveKey != nil || slot.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_UNSPECIFIED ||
			!strings.Contains(strings.Join(slot.GetConflicts(), ";"), "naa.5000c500a1b2c3e2") {
			t.Fatalf("%s: contradicting evidence must name no drive and list candidates: %v", id, slot)
		}
	}
	if slot := slotRecord(t, records, "slot/5003048001c0ffee/n3"); slot.GetDriveKey() != "wwn:naa.5000c500a1b2c3e4" {
		t.Fatalf("unrelated slot lost its drive: %v", slot)
	}
}

func TestJoinRuleNotInstalledContradictsDrive(t *testing.T) {
	t.Parallel()
	f, fake := fourBayShelf(t, false)
	fake.pages["sg6"] = sesSlotPages([]byte{5, 1, 5, 1},
		[]uint64{0x5000c500a1b2c301, 0x5000c500a1b2c302, 0, 0x5000c500a1b2c304})
	records := collectFixture(t, f, fake)
	requireJoinRule(t, records)
	if slot := slotRecord(
		t,
		records,
		"slot/5003048001c0ffee/n0",
	); slot.DriveKey != nil ||
		len(slot.GetConflicts()) == 0 {
		t.Fatalf("a not-installed slot whose address names a drive: %v", slot)
	}
}

func TestJoinRuleTwoDrivesClaimOneFirmwareBay(t *testing.T) {
	t.Parallel()
	f := buildSharedShelfHost(t, 1, "0000:03:00.0", []sharedShelfDrive{
		{"sdb", "naa.5000cca0dead0000", 0, 0}, {"sdc", "naa.5000cca0aaaa0000", 0, 1},
		{"sdd", "naa.5000cca0aaaa0002", 2, 2},
	})
	records := collectFixture(t, f, nil)
	requireJoinRule(t, records)
	slot := slotRecord(t, records, "slot/500a098000c0ffe0/b0")
	conflicts := strings.Join(slot.GetConflicts(), ";")
	if slot.DriveKey != nil || !strings.Contains(conflicts, "naa.5000cca0dead0000") ||
		!strings.Contains(conflicts, "naa.5000cca0aaaa0000") {
		t.Fatalf("two drives claiming one bay: %v", slot)
	}
	if other := slotRecord(t, records, "slot/500a098000c0ffe0/b2"); other.GetDriveKey() != "wwn:naa.5000cca0aaaa0002" {
		t.Fatalf("unrelated bay: %v", other)
	}
}

func TestJoinRuleNoFirmwareCopyOfSESSlot(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	generic := addShelfHost(f, shelfSpec{host: 6, logicalID: shelfID, firmwareID: shelfID + 0x10, components: 2,
		drives: []shelfDriveSpec{
			{"sdb", "naa.5000c500a1b2c3e1", 0x5000c500a1b2c301, 0, 0},
			{"sdc", "naa.5000c500a1b2c3e2", 0x5000c500a1b2c302, 1, 1},
		}})
	fake := &fakeSES{pages: map[string]map[ses.Page][]byte{generic: sesSlotPages([]byte{1, 1},
		[]uint64{0x5000c500a1b2c301, 0x5000c500a1b2c302})}}
	records := collectFixture(t, f, fake)
	requireJoinRule(t, records)
	if n := countRecords(records, enclosureRecordPrefix); n != 1 {
		t.Fatalf("a firmware-only copy of SES slots: %d enclosures", n)
	}
	if slot := slotRecord(t, records, "slot/5003048001c0ffee/n1"); slot.GetDriveKey() != "wwn:naa.5000c500a1b2c3e2" {
		t.Fatalf("SES slot: %v", slot)
	}
}

func TestJoinRuleEqualIdentifierWithContradictingSlots(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	first := addShelfHost(f, shelfSpec{host: 6, logicalID: shelfID, components: 0, drives: []shelfDriveSpec{
		{"sdb", "naa.5000c500a1b2c3e1", 0x5000c500a1b2c301, -1, -1},
	}})
	// A second shelf reporting the same identifier names another known drive
	// in the same element: the processors contradict each other.
	second := addShelfHost(f, shelfSpec{host: 7, logicalID: shelfID, drives: []shelfDriveSpec{
		{"sdc", "naa.5000c50099990e01", 0x5000c50099990001, -1, -1},
	}})
	fake := &fakeSES{pages: map[string]map[ses.Page][]byte{
		first:  sesSlotPages([]byte{1, 5}, []uint64{0x5000c500a1b2c301, 0}),
		second: sesSlotPages([]byte{1, 5}, []uint64{0x5000c50099990001, 0}),
	}}
	records := collectFixture(t, f, fake)
	requireJoinRule(t, records)
	if n := countRecords(records, enclosureRecordPrefix); n != 2 {
		t.Fatalf("two shelves with one logical identifier but different drives were merged: %d", n)
	}
	for id, record := range records {
		if enclosure := record.GetEnclosure(); enclosure != nil && len(enclosure.GetConflicts()) == 0 {
			t.Fatalf("%s: unmerged processors with an equal identifier need a conflict: %v", id, enclosure)
		}
	}
}

func TestJoinRulePartialProcessorReadKeepsOneSlotPerBay(t *testing.T) {
	t.Parallel()
	f, fake := buildDualShelf(t, shelfID, shelfID, true)
	fake.errs = map[string]map[ses.Page]error{"sg5": pageError(ses.PageAdditionalStatus, ses.ErrDevice)}
	records := collectFixture(t, f, fake)
	requireJoinRule(t, records)
	if n := countRecords(records, slotRecordPrefix); n != 2 {
		t.Fatalf("a partial read gave %d slots for 2 bays: %v", n, slices.Sorted(func(yield func(string) bool) {
			for id := range slotsOf(records) {
				if !yield(id) {
					return
				}
			}
		}))
	}
	for bay, wwn := range []string{"naa.5000c500a1b2c301", "naa.5000c500a1b2d301"} {
		if slot := slotRecord(
			t,
			records,
			"slot/5003048001c0ffee/n"+strconv.Itoa(bay),
		); slot.GetDriveKey() != "wwn:"+wwn {
			t.Fatalf("bay %d: %v", bay, slot)
		}
	}
}

func TestJoinRuleSlotIDsSurviveTemporaryPageFailure(t *testing.T) {
	t.Parallel()
	t.Run("kernel-components", func(t *testing.T) {
		t.Parallel()
		f, fake := fourBayShelf(t, false)
		requireStableSlotIDs(t, f, fake)
	})
	t.Run("earlier-read", func(t *testing.T) {
		t.Parallel()
		f, fake := fourBayShelf(t, false)
		f.remove("sys/devices/pci0000:00/0000:00:02.0/0000:16:00.0/host6/port-6:0/expander-6:0/port-6:0:24/" +
			"end_device-6:0:24/target6:0:24/6:0:24:0/enclosure")
		requireStableSlotIDs(t, f, fake)
	})
	// A new broker has no earlier read: element keys, which never collide
	// with slot numbers, and no kernel link without a decoded page 10.
	t.Run("fresh-broker", func(t *testing.T) {
		t.Parallel()
		f, fake := fourBayShelf(t, false)
		fake.errs = map[string]map[ses.Page]error{"sg6": pageError(ses.PageAdditionalStatus, ses.ErrDevice)}
		records := collectFixture(t, f, fake)
		for id, slot := range slotsOf(records) {
			if !strings.Contains(id, "/e") || slot.DriveKey != nil {
				t.Fatalf("fresh broker without page 10: %s %v", id, slot)
			}
		}
	})
}

// requireStableSlotIDs compares slot ids of a complete read with a read of the
// same broker whose page 10 fails.
func requireStableSlotIDs(t *testing.T, f *sysfsFixture, fake *fakeSES) {
	t.Helper()
	c := newDriveCollector(f.roots(), fake)
	ids := func() []string {
		var out []string
		for _, record := range collectFixtureBatch(t, c, time.Second).GetRecords() {
			if record.GetDriveSlot() != nil {
				out = append(out, record.GetId())
			}
		}
		return out
	}
	before := ids()
	fake.mu.Lock()
	fake.errs = map[string]map[ses.Page]error{"sg6": pageError(ses.PageAdditionalStatus, ses.ErrDevice)}
	fake.mu.Unlock()
	if after := ids(); !slices.Equal(before, after) {
		t.Fatalf("slot ids changed after a page 10 failure: %v -> %v", before, after)
	}
}

// subenclosurePages describes two subenclosures with two array slots each,
// both numbered 0 and 1, and one address per slot.
func subenclosurePages(id uint64, addresses [4]uint64) map[ses.Page][]byte {
	primary := make([]byte, 40)
	primary[0], primary[2], primary[3] = 0x01, 1, 36
	binary.BigEndian.PutUint64(primary[4:12], id)
	copy(primary[12:], "EXAMPLE SHELF-FRONTREAR 0003")
	secondary := make([]byte, 40)
	secondary[1], secondary[2], secondary[3] = 1, 1, 36
	body := slices.Concat(primary, secondary, []byte{0x17, 2, 0, 0, 0x17, 2, 1, 0})
	configuration := sesPage(0x01, body)
	configuration[1] = 1
	status := sesPage(0x02, []byte{0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0})
	labels := sesPage(0x07, []byte{
		0, 0, 0, 0, 0, 0, 0, 7, 'F', 'r', 'o', 'n', 't', ' ', '0', 0, 0, 0, 7, 'F', 'r', 'o', 'n', 't', ' ', '1',
		0, 0, 0, 0, 0, 0, 0, 6, 'R', 'e', 'a', 'r', ' ', '0', 0, 0, 0, 6, 'R', 'e', 'a', 'r', ' ', '1',
	})
	var additional []byte
	for i, position := range []byte{1, 2, 4, 5} {
		d := []byte{0x16, 34, 1, position, 1, 0, 0, byte(i % 2)}
		phy := make([]byte, 28)
		binary.BigEndian.PutUint64(phy[12:20], addresses[i])
		additional = append(append(additional, d...), phy...)
	}
	return sesPages(configuration, status, labels, sesPage(0x0a, additional))
}

func TestJoinRuleSubenclosuresKeepSeparateSlots(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	generic := addShelfHost(f, shelfSpec{host: 6, logicalID: shelfID, drives: []shelfDriveSpec{
		{"sdb", "naa.5000c500a1b2c3b0", 0x5000c500a1b2c3a0, -1, -1},
	}})
	fake := &fakeSES{pages: map[string]map[ses.Page][]byte{
		generic: subenclosurePages(shelfID, [4]uint64{0x5000c50099990000, 0x5000c50099990001, 0x5000c500a1b2c3a0, 0}),
	}}
	records := collectFixture(t, f, fake)
	requireJoinRule(t, records)
	slots := slotsOf(records)
	if len(slots) != 4 {
		t.Fatalf("four elements in two subenclosures gave %d slots", len(slots))
	}
	for id, slot := range slots {
		if slot.GetLabel() == "Rear 0" && slot.GetDriveKey() != "wwn:naa.5000c500a1b2c3b0" {
			t.Fatalf("%s: drive missing from its rear slot: %v", id, slot)
		}
		if slot.GetLabel() != "Rear 0" && slot.DriveKey != nil {
			t.Fatalf("%s: drive placed in the wrong subenclosure: %v", id, slot)
		}
		if slot.SubenclosureId == nil || slot.GetElementType() != 0x17 {
			t.Fatalf("%s: subenclosure or type missing: %v", id, slot)
		}
	}
}

func TestJoinRuleDuplicateDescriptorNamesDoNotJoin(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	drives := make([]shelfDriveSpec, 0, 4)
	for i := range 4 {
		n := strconv.Itoa(i)
		drives = append(drives, shelfDriveSpec{"sd" + string(rune('b'+i)), "naa.5000c500a1b2c32" + n,
			0x5000c500a1b2c310 + uint64(i), -1, i})
	}
	generic := addShelfHost(f, shelfSpec{host: 6, logicalID: shelfID, components: 4, drives: drives})
	// The kernel names duplicate descriptors "Disk", "Disk-1", ...; page 10 fails.
	enclosure := "sys/devices/pci0000:00/0000:00:02.0/0000:16:00.0/host6/port-6:0/expander-6:0/port-6:0:24/" +
		"end_device-6:0:24/target6:0:24/6:0:24:0/enclosure/6:0:24:0/"
	for i, name := range []string{"Disk", "Disk-1", "Disk-2", "Disk-3"} {
		if err := renameFixture(f, enclosure+"Slot "+strconv.Itoa(i), enclosure+name); err != nil {
			t.Fatal(err)
		}
	}
	pages := sesSlotPages([]byte{1, 1, 1, 1}, []uint64{1, 2, 3, 4})
	pages[ses.PageElementDescriptor] = sesLabels("Disk", "Disk", "Disk", "Disk")
	fake := &fakeSES{
		pages: map[string]map[ses.Page][]byte{generic: pages},
		errs:  map[string]map[ses.Page]error{generic: pageError(ses.PageAdditionalStatus, ses.ErrDevice)},
	}
	records := collectFixture(t, f, fake)
	requireJoinRule(t, records)
	if n := len(slotsOf(records)); n != 4 {
		t.Fatalf("duplicate names merged slots: %d", n)
	}
}

func TestJoinRuleProcessorFirmwareIdentifierKeepsOneShelf(t *testing.T) {
	t.Parallel()
	f := buildSharedShelfHost(t, 1, "0000:03:00.0", []sharedShelfDrive{
		{"sdb", "naa.5000cca0aaaa0001", 1, 0}, {"sdc", "naa.5000cca0aaaa0000", 0, 1},
	})
	// No kernel ses module: no enclosure class directory. SES is unreadable.
	f.remove("sys/devices/pci0000:00/0000:00:02.0/0000:03:00.0/host1/port-1:0/expander-1:0/port-1:0:2/" +
		"end_device-1:0:2/target1:0:2/1:0:2:0/enclosure")
	records := collectFixture(t, f, &fakeSES{openErr: map[string]error{"sg1": errFixturePermission}})
	requireJoinRule(t, records)
	if n := countRecords(records, enclosureRecordPrefix); n != 1 {
		t.Fatalf("one shelf gave %d enclosure records", n)
	}
	enclosure := requireRecord(t, records, "enclosure/500a098000c0ffe0", (*v1.Record).GetEnclosure)
	if len(enclosure.GetProcessors()) != 1 || enclosure.GetSlotCount() != 2 ||
		enclosure.GetProcessors()[0].GetFirmwareEnclosureIdentifier() != sharedShelfID {
		t.Fatalf("processor-backed shelf from firmware identifiers: %v", enclosure)
	}
	if slot := slotRecord(t, records, "slot/500a098000c0ffe0/b0"); slot.GetDriveKey() != "wwn:naa.5000cca0aaaa0000" {
		t.Fatalf("firmware bay: %v", slot)
	}
}

func TestIdentityNVMeNamespacesArePathsOfOneDrive(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	controller := f.pci("0000:00:1d.0", "0000:81:00.0") + "/nvme/nvme0"
	f.subsystem(controller, "nvme")
	f.write(controller+"/serial", "S4EVNF0M123456")
	f.write(controller+"/model", "Example NVMe SSD 1TB")
	f.write(controller+"/subsysnqn", "nqn.2014.08.org.nvmexpress:144d144dS4EVNF0M123456")
	for i, wwid := range []string{"eui.0025385b71b0a1b2", "eui.0025385b71b0a1b3"} {
		name := "nvme0n" + strconv.Itoa(i+1)
		namespace := controller + "/" + name
		f.link(namespace+"/device", controller)
		f.subsystem(namespace, "block")
		f.write(namespace+"/dev", "259:"+strconv.Itoa(i))
		f.write(namespace+"/size", "1000")
		f.write(namespace+"/wwid", wwid)
		f.link("sys/block/"+name, namespace)
	}
	records := collectFixture(t, f, nil)
	if n := countRecords(records, driveRecordPrefix); n != 1 {
		t.Fatalf("two namespaces of one controller gave %d drives", n)
	}
	drive := driveRecord(t, records, "serial::Example NVMe SSD 1TB:S4EVNF0M123456")
	if len(drive.GetPaths()) != 2 || drive.GetDrive().Wwn != nil {
		t.Fatalf("namespaces must be paths and namespace identifiers are not drive WWNs: %v", drive)
	}
}

func TestIdentityRejectsWWNEqualToPathAddress(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	addShelfHost(f, shelfSpec{host: 6, drives: []shelfDriveSpec{
		{"sdb", "naa.500304800a0b1c01", 0x500304800a0b1c01, -1, -1},
	}})
	records := collectFixture(t, f, nil)
	if drive := diskRecord(t, records, "sdb").GetDrive(); drive.Wwn != nil {
		t.Fatalf("a WWN that equals the path SAS address follows the bay, not the drive: %v", drive)
	}
}

func TestIdentityNeverMergesUSBPaths(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	usb := f.pci("0000:00:14.0") + "/usb1"
	f.subsystem(usb, "usb")
	for i := range 2 {
		n := strconv.Itoa(i)
		port := usb + "/1-" + n
		f.subsystem(port, "usb")
		device := f.scsiDevice(f.scsiHost(port+"/1-"+n+":1.0", 8+i, "usb-storage"), strconv.Itoa(8+i)+":0:0:0", 0,
			map[string]string{"vendor": "JMicron", "model": "Dual Bay", "wwid": "naa.5000000000000001"})
		f.writeBytes(device+"/vpd_pg80", vpdSerial("CLONED"))
		f.block(device, "sd"+string(rune('x'+i)), "8:"+strconv.Itoa(96+16*i), 1000)
	}
	records := collectFixture(t, f, nil)
	if n := countRecords(records, driveRecordPrefix); n != 2 {
		t.Fatalf("two USB bridge bays were merged: %d drives", n)
	}
}

func TestOpticalDrivesHaveNoMedium(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	host := f.scsiHost(f.pci("0000:00:1f.2")+"/ata2", 2, "ahci")
	device := f.scsiDevice(host, "2:0:0:0", 5, map[string]string{"vendor": "QEMU", "model": "QEMU DVD-ROM"})
	f.write(f.block(device, "sr0", "11:0", 0)+"/queue/rotational", "0")
	records := collectFixture(t, f, nil)
	if disk := diskRecord(t, records, "sr0"); disk.GetMedium() != v1.DiskMedium_DISK_MEDIUM_UNSPECIFIED {
		t.Fatalf("optical drive medium: %v", disk)
	}
}

func TestSESCommandsAreBoundedAndDeferredAfterTimeout(t *testing.T) {
	t.Parallel()
	f, fake := fourBayShelf(t, false)
	fake.errs = map[string]map[ses.Page]error{"sg6": pageError(ses.PageConfiguration, ses.ErrTimeout)}
	c := newDriveCollector(f.roots(), fake)
	if read := processorRead(
		t,
		collectFixtureBatch(t, c, time.Second),
	); read != v1.EnclosureRead_ENCLOSURE_READ_TIMEOUT {
		t.Fatalf("first read: %v", read)
	}
	if read := processorRead(
		t,
		collectFixtureBatch(t, c, time.Second),
	); read != v1.EnclosureRead_ENCLOSURE_READ_DEFERRED {
		t.Fatalf("second read must be deferred: %v", read)
	}
	if got := fake.commands(); len(got) != 1 {
		t.Fatalf("commands after a timeout: %v", got)
	}
	fake.errs = nil
	collectFixtureBatch(t, newDriveCollector(f.roots(), fake), time.Second)
	if got := fake.commands(); len(got) != 1+4 {
		t.Fatalf("one collection sends at most four commands: %v", got)
	}
	if fake.dirty.Load() {
		t.Fatal("a page buffer was not zeroed before a command")
	}
}

func TestBudgetKeepsSlotsWithTheirDrives(t *testing.T) {
	t.Parallel()
	enclosures := []*v1.Record{{Id: "enclosure/1", Value: &v1.Record_Enclosure{Enclosure: &v1.Enclosure{}}}}
	slots := make([]*v1.Record, 0, devicedetails.MaxTopologyRecords)
	drives := make([]*v1.Record, 0, devicedetails.MaxTopologyRecords)
	for i := range devicedetails.MaxTopologyRecords {
		key := "wwn:naa.5000c5000000" + strconv.Itoa(1000+i)
		slots = append(slots, &v1.Record{Id: "slot/1/n" + strconv.Itoa(i), Value: &v1.Record_DriveSlot{
			DriveSlot: &v1.DriveSlot{EnclosureId: "enclosure/1", DriveKey: new(key)},
		}})
		drives = append(drives, &v1.Record{Id: driveRecordPrefix + key, Value: &v1.Record_PhysicalDrive{
			PhysicalDrive: &v1.PhysicalDrive{Drive: &v1.DriveRef{Key: key}},
		}})
	}
	m := &v1.Metadata{EnumerationComplete: new(true)}
	kept := map[string]bool{}
	for _, record := range budgetTopologyRecords(enclosures, slots, drives, nil, m) {
		kept[record.GetId()] = true
	}
	for _, record := range slots {
		if kept[record.GetId()] && !kept[driveRecordPrefix+record.GetDriveSlot().GetDriveKey()] {
			t.Fatalf("%s kept without its drive", record.GetId())
		}
	}
	if m.GetEnumerationComplete() {
		t.Fatal("a truncated reply must be incomplete")
	}
}

func TestJoinRuleAlignsElementsAcrossProcessorsWithoutComponents(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	pages := map[string]map[ses.Page][]byte{}
	for side, host := range []int{6, 7} {
		drives := []shelfDriveSpec{
			{"sd" + string(rune('b'+side)), "naa.5000c500a1b2c3f1", 0x5000c500a1b2c301 + uint64(side), -1, -1},
			{"sd" + string(rune('d'+side)), "naa.5000c500a1b2c3f2", 0x5000c500a1b2d301 + uint64(side), -1, -1},
		}
		generic := addShelfHost(f, shelfSpec{host: host, logicalID: shelfID, drives: drives})
		pages[generic] = sesSlotPages([]byte{1, 1}, []uint64{drives[0].address, drives[1].address})
	}
	fake := &fakeSES{pages: pages,
		errs: map[string]map[ses.Page]error{"sg7": pageError(ses.PageAdditionalStatus, ses.ErrDevice)}}
	records := collectFixture(t, f, fake)
	requireJoinRule(t, records)
	if n := len(slotsOf(records)); n != 2 {
		t.Fatalf("two processors of one shelf gave %d slots for 2 bays", n)
	}
	for bay, wwn := range []string{"naa.5000c500a1b2c3f1", "naa.5000c500a1b2c3f2"} {
		if slot := slotRecord(
			t,
			records,
			"slot/5003048001c0ffee/n"+strconv.Itoa(bay),
		); slot.GetDriveKey() != "wwn:"+wwn {
			t.Fatalf("bay %d: %v", bay, slot)
		}
	}
}

// TestSESTransportFailureIsDeferred: a command the kernel aborted or reset
// pauses the processor like a timeout; a device error status does not.
func TestSESTransportFailureIsDeferred(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]v1.EnclosureRead{
		ses.ErrTransport: v1.EnclosureRead_ENCLOSURE_READ_DEFERRED,
		ses.ErrDevice:    v1.EnclosureRead_ENCLOSURE_READ_DEVICE_ERROR,
	} {
		f, fake := fourBayShelf(t, false)
		fake.errs = map[string]map[ses.Page]error{"sg6": pageError(ses.PageConfiguration, err)}
		c := newDriveCollector(f.roots(), fake)
		collectFixtureBatch(t, c, time.Second)
		if read := processorRead(t, collectFixtureBatch(t, c, time.Second)); read != want {
			t.Fatalf("%v: second read %v, want %v", err, read, want)
		}
	}
}

// TestHiddenNVMePathNodesDoNotMakeResultsPartial: with native NVMe multipath
// the per-controller nodes (nvmeXcYnZ) are hidden and have no device number.
func TestHiddenNVMePathNodesDoNotMakeResultsPartial(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	for _, name := range []string{"nvme0c0n1", "nvme0c1n1"} {
		path := "sys/devices/virtual/nvme-subsystem/nvme-subsys0/" + name
		f.write(path+"/hidden", "1")
		f.link("sys/block/"+name, path)
	}
	batch := collectFixtureBatch(t, newDriveCollector(f.roots(), nil), time.Second)
	if !batch.GetMetadata().GetEnumerationComplete() || len(batch.GetRecords()) != 0 {
		t.Fatalf("hidden NVMe path nodes: complete=%v records=%v",
			batch.GetMetadata().GetEnumerationComplete(), batch.GetRecords())
	}
}

// TestSESRefusalFollowsTheProcessorSASAddress (V6): after an IOM reset the
// processor may come back with a new generic node and SCSI address.
func TestSESRefusalFollowsTheProcessorSASAddress(t *testing.T) {
	t.Parallel()
	address := uint64(0x500304800a0000ff)
	before := &linuxProcessor{
		proc:       &v1.EnclosureProcessor{ScsiAddress: "6:0:24:0"},
		genericDev: 4,
		sasAddress: &address,
	}
	after := &linuxProcessor{proc: &v1.EnclosureProcessor{ScsiAddress: "6:0:31:0"}, genericDev: 9, sasAddress: &address}
	gate := newProcessorGate()
	if read := gate.acquire(
		before.genericDev,
		processorKeys(before),
	); read != v1.EnclosureRead_ENCLOSURE_READ_UNSPECIFIED {
		t.Fatalf("first acquire: %v", read)
	}
	gate.release(before.genericDev, processorKeys(before), true)
	if read := gate.acquire(after.genericDev, processorKeys(after)); read != v1.EnclosureRead_ENCLOSURE_READ_DEFERRED {
		t.Fatalf("re-registered processor was queried again: %v", read)
	}
}

// TestKnownRiskProcessorsIncludeOEMAndUnreadableIdentification (V7).
func TestKnownRiskProcessorsIncludeOEMAndUnreadableIdentification(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		vendor, product *string
		risk            bool
	}{
		{new("NETAPP  "), new("DS424IOM6"), true},
		{new("NETAPP"), new("DS212IOM12"), true},
		{new("IBM"), new("EXN3000"), true},
		{new("IBM     "), new("EXN3500 SAS"), true},
		{nil, new("SHELF"), true},
		{new("LSI"), nil, true},
		{new(" "), new("SHELF"), true},
		{new("EXAMPLE"), new("SHELF-4SLOT"), false},
		{new("IBM"), new("2145"), false},
	} {
		if got := knownRiskProcessor(test.vendor, test.product); got != test.risk {
			t.Fatalf("%v %v: risk %v, want %v", test.vendor, test.product, got, test.risk)
		}
	}
}

// TestPassiveLinkWithoutHBABayDoesNotCancelAgreement (V3): the kernel links
// drive D in slot 1 but the HBA gives D no bay, and the HBA places drive E in
// bay 1. Slot 1 must not name E; slots 0 and 3, where both agree, stay named.
func TestPassiveLinkWithoutHBABayDoesNotCancelAgreement(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	addShelfHost(f, shelfSpec{host: 6, logicalID: shelfID, firmwareID: shelfID, components: 4,
		drives: []shelfDriveSpec{
			{"sdb", "naa.5000c500a1b2c3e1", 0x5000c500a1b2c301, 0, 0},
			{"sdc", "naa.5000c500a1b2c3e2", 0x5000c500a1b2c302, -1, 1},
			{"sdd", "naa.5000c500a1b2c3e3", 0x5000c500a1b2c303, 1, -1},
			{"sde", "naa.5000c500a1b2c3e4", 0x5000c500a1b2c304, 3, 3},
		}})
	records := collectFixture(t, f, nil)
	requireJoinRule(t, records)
	if slot := slotRecord(
		t,
		records,
		"slot/5003048001c0ffee/b1",
	); slot.DriveKey != nil ||
		len(slot.GetConflicts()) == 0 {
		t.Fatalf("slot 1 named a drive the kernel contradicts: %v", slot)
	}
	for bay, wwn := range map[string]string{"b0": "naa.5000c500a1b2c3e1", "b3": "naa.5000c500a1b2c3e4"} {
		if slot := slotRecord(t, records, "slot/5003048001c0ffee/"+bay); slot.GetDriveKey() != "wwn:"+wwn ||
			slot.GetJoin() != v1.SlotJoin_SLOT_JOIN_KERNEL_LINK_AND_FIRMWARE_BAY {
			t.Fatalf("%s lost its agreed drive: %v", bay, slot)
		}
	}
}

// TestPassiveFallbackKernelLinkContradictsHBA (V3): without agreement in two
// bays, the HBA numbers name drives, but a kernel link to another drive at
// the same number is a conflict.
func TestPassiveFallbackKernelLinkContradictsHBA(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	addShelfHost(f, shelfSpec{host: 6, logicalID: shelfID, firmwareID: shelfID, components: 2,
		drives: []shelfDriveSpec{
			{"sdc", "naa.5000c500a1b2c3e2", 0x5000c500a1b2c302, -1, 1},
			{"sdd", "naa.5000c500a1b2c3e3", 0x5000c500a1b2c303, 1, -1},
		}})
	records := collectFixture(t, f, nil)
	requireJoinRule(t, records)
	if slot := slotRecord(
		t,
		records,
		"slot/5003048001c0ffee/b1",
	); slot.DriveKey != nil ||
		len(slot.GetConflicts()) == 0 {
		t.Fatalf("an HBA-only slot ignored a contradicting kernel link: %v", slot)
	}
}

// TestPassiveBaysOfTwoFirmwareIdentifiersAreJoined: an enclosure known by two
// HBA firmware enclosure identifiers (one per IOM) can number the same bay
// for different drives. Both claimants stay on the slot, so it names no drive,
// in every collection.
func TestPassiveBaysOfTwoFirmwareIdentifiersAreJoined(t *testing.T) {
	t.Parallel()
	a := &v1.PhysicalDrive{Drive: &v1.DriveRef{Key: "wwn:naa.5000c500a1b2c3e1"}}
	b := &v1.PhysicalDrive{Drive: &v1.DriveRef{Key: "wwn:naa.5000c500a1b2c3e2"}}
	for range 64 {
		g := &linuxEnclosureGroup{enclosure: &v1.Enclosure{}, ids: []uint64{0x129f, 0x109f}}
		drives := &linuxDrives{byBay: map[firmwareBay][]*v1.PhysicalDrive{
			{enclosure: 0x129f, bay: 0}: {a},
			{enclosure: 0x109f, bay: 0}: {b},
		}}
		g.passiveSlots(nil, drives, nil)
		if len(g.views) != 1 || len(g.views[0].drives()) != 2 {
			t.Fatalf("bay 0 lost a claimant: %+v", g.views)
		}
	}
}

// TestFirmwareBaysOfADriveKeepOneOrder: conflict texts follow the order of a
// drive's HBA bays, so the same collection must list them in the same order.
func TestFirmwareBaysOfADriveKeepOneOrder(t *testing.T) {
	t.Parallel()
	drive := &v1.PhysicalDrive{Drive: &v1.DriveRef{Key: "wwn:naa.5000c500a1b2c3e1"}}
	byBay := map[firmwareBay][]*v1.PhysicalDrive{}
	for bay := range uint32(16) {
		byBay[firmwareBay{enclosure: uint64(bay % 2), bay: bay}] = []*v1.PhysicalDrive{drive}
	}
	for range 32 {
		bays := firmwareBaysByDrive(&linuxDrives{byBay: byBay})[drive]
		if len(bays) != 16 || !slices.IsSortedFunc(bays, compareBay) {
			t.Fatalf("bays out of order: %v", bays)
		}
	}
}
