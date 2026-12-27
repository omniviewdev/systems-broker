//go:build linux

package host

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Invented identifiers for a shared 24-bay shelf and an internal backplane.
const (
	sharedShelfID   = 0x500a098000c0ffe0
	internalBackID  = 0x5d0946600aa0b0c0
	sharedShelfBays = 24
)

// sharedShelfDrive is one shelf drive; end lists its end device number, which
// does not follow the bay on real hosts.
type sharedShelfDrive struct {
	name string
	wwn  string
	bay  int
	end  int
}

// buildSharedShelfHost models one host attached to a shared 24-bay shelf
// through its own HBA and I/O module. The enclosure processor is itself a SAS
// end device carrying bay 0 and the shelf identifier, like the disk in bay 0.
// As observed on two hosts sharing a DS424 IOM6 shelf, every kernel component
// with a drive links it, and the component slot equals the HBA bay.
func buildSharedShelfHost(t *testing.T, hostNumber int, bdf string, drives []sharedShelfDrive) *sysfsFixture {
	t.Helper()
	f := newSysfsFixture(t)
	host := f.scsiHost(f.pci("0000:00:02.0", bdf), hostNumber, "mpt3sas")
	h := strconv.Itoa(hostNumber)
	expander := f.sasNode(host, "expander-"+h+":0", 0x500a098000c0ff00, nil)
	shelf := map[string]string{"enclosure_identifier": "0x" + strconv.FormatUint(sharedShelfID, 16)}
	linked := map[int]string{}
	for _, drive := range drives {
		address := "end_device-" + h + ":0:" + strconv.Itoa(drive.end)
		shelf["bay_identifier"] = strconv.Itoa(drive.bay)
		end := f.sasNode(expander, address, 0x5000cca000000000+uint64(drive.bay)<<4+uint64(hostNumber), shelf)
		device := f.scsiDevice(end, h+":0:"+strconv.Itoa(drive.end)+":0", 0, map[string]string{
			"vendor": "NETAPP", "model": "X357_HAKPE3T8A", "wwid": drive.wwn,
		})
		f.block(device, drive.name, "8:"+strconv.Itoa(16*drive.end), 1000)
		if linked[drive.bay] == "" {
			linked[drive.bay] = device
		}
	}
	components := make([]fixtureComponent, 0, sharedShelfBays)
	for bay := range sharedShelfBays {
		components = append(components, fixtureComponent{name: strconv.Itoa(bay), slot: bay, device: linked[bay]})
	}
	shelf["bay_identifier"] = "0" // The processor carries bay 0 too.
	processorEnd := f.sasNode(expander, "end_device-"+h+":0:"+strconv.Itoa(len(drives)), 0x500a098000c0ff3e, shelf)
	dir := f.processor(processorEnd, h+":0:"+strconv.Itoa(len(drives))+":0", "sg"+h, "21:"+h, sharedShelfID,
		components...)
	f.write(dir+"/vendor", "NETAPP")
	f.write(dir+"/model", "DS424IOM6")
	// Kernel 6.8 adds non-component directories beside the 24 components.
	enclosure := dir + "/enclosure/" + h + ":0:" + strconv.Itoa(len(drives)) + ":0"
	f.mkdir(enclosure + "/firmware")
	f.mkdir(enclosure + "/statistics")
	return f
}

func sharedShelfView(t *testing.T, records map[string]*v1.Record) map[string]string {
	t.Helper()
	view := map[string]string{}
	for id, record := range records {
		switch {
		case record.GetDriveSlot() != nil:
			view[id] = record.GetDriveSlot().GetDriveKey()
		case record.GetPhysicalDrive() != nil, record.GetEnclosure() != nil:
			view[id] = ""
		}
	}
	return view
}

func TestDriveTopologySharedShelfJoinsAcrossHosts(t *testing.T) {
	t.Parallel()
	nodeA := buildSharedShelfHost(t, 1, "0000:03:00.0", []sharedShelfDrive{
		{"sdb", "naa.5000cca0aaaa0001", 1, 0}, {"sdc", "naa.5000cca0aaaa0000", 0, 1},
		{"sdd", "naa.5000cca0aaaa0002", 2, 2},
	})
	nodeB := buildSharedShelfHost(t, 7, "0000:81:00.0", []sharedShelfDrive{
		{"sdq", "naa.5000cca0aaaa0000", 0, 0}, {"sdr", "naa.5000cca0aaaa0001", 1, 1},
		{"sds", "naa.5000cca0aaaa0002", 2, 2},
	})
	recordsA, recordsB := collectFixture(t, nodeA, nil), collectFixture(t, nodeB, nil)
	viewA, viewB := sharedShelfView(t, recordsA), sharedShelfView(t, recordsB)
	if len(viewA) == 0 || len(viewA) != len(viewB) {
		t.Fatalf("hosts disagree on shelf records: %v vs %v", viewA, viewB)
	}
	for id, drive := range viewA {
		if other, ok := viewB[id]; !ok || other != drive {
			t.Fatalf("record %s differs across hosts: %q vs %q", id, drive, other)
		}
	}
	const prefix = "slot/500a098000c0ffe0/b" // HBA firmware numbering
	for bay, wwn := range []string{"naa.5000cca0aaaa0000", "naa.5000cca0aaaa0001", "naa.5000cca0aaaa0002"} {
		slot := slotRecord(t, recordsA, prefix+strconv.Itoa(bay))
		if slot.GetDriveKey() != "wwn:"+wwn || slot.GetJoin() != v1.SlotJoin_SLOT_JOIN_KERNEL_LINK_AND_FIRMWARE_BAY ||
			slot.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED {
			t.Fatalf("bay %d must join its disk, not the enclosure processor: %v", bay, slot)
		}
	}
	// Kernel slots and HBA bays agree: every bay is listed on the "b" scale.
	unknown := slotRecord(t, recordsA, prefix+"23")
	if unknown.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_UNSPECIFIED || unknown.DriveKey != nil {
		t.Fatalf("a bay without evidence must stay unknown: %v", unknown)
	}
	enclosure := requireRecord(t, recordsA, "enclosure/500a098000c0ffe0", (*v1.Record).GetEnclosure)
	if enclosure.GetSlotCount() != sharedShelfBays || enclosure.GetVendor() != "NETAPP" ||
		enclosure.GetProduct() != "DS424IOM6" || enclosure.GetLogicalIdentifier() != sharedShelfID {
		t.Fatalf("slots are counted by component attributes, not directories: %v", enclosure)
	}
}

// buildMixedHost adds a backplane without SES, RAID passthrough SSDs, a USB
// card reader and an empty floppy drive beside one shelf.
func buildMixedHost(t *testing.T) *sysfsFixture {
	t.Helper()
	f := buildSharedShelfHost(t, 1, "0000:03:00.0", []sharedShelfDrive{{"sdb", "naa.5000cca0aaaa0001", 1, 0}})
	internal := f.scsiHost(f.pci("0000:00:01.0", "0000:02:00.0"), 2, "mpt3sas")
	for i, bay := range []int{2, 5} {
		n := strconv.Itoa(i)
		end := f.sasNode(internal, "end_device-2:"+n, 0x5000c50011110000+uint64(bay), map[string]string{
			"enclosure_identifier": "0x" + strconv.FormatUint(internalBackID, 16), "bay_identifier": strconv.Itoa(bay),
		})
		device := f.scsiDevice(end, "2:0:"+n+":0", 0, map[string]string{
			"vendor": "SEAGATE", "model": "ST600MM0208", "wwid": "naa.5000c5001111000" + n,
		})
		f.block(device, "sdi"+n, "65:"+n, 1000)
	}
	raid := f.scsiHost(f.pci("0000:00:03.0", "0000:05:00.0"), 0, "megaraid_sas")
	for i := range 2 {
		n := strconv.Itoa(i)
		device := f.scsiDevice(raid, "0:0:"+n+":0", 0, map[string]string{
			"vendor": "ATA", "model": "SAMSUNG MZ7LH960", "wwid": "naa.5002538e0000000" + n,
		})
		f.block(device, "sdr"+n, "66:"+n, 1000)
	}
	usb := f.pci("0000:00:14.0") + "/usb1/1-3/1-3:1.0"
	f.subsystem(f.pci("0000:00:14.0")+"/usb1", "usb")
	f.subsystem(f.pci("0000:00:14.0")+"/usb1/1-3", "usb")
	reader := f.scsiDevice(f.scsiHost(usb, 9, "usb-storage"), "9:0:0:0", 0, map[string]string{
		"vendor": "Generic", "model": "SD/MMC CRW",
	})
	f.write(f.block(reader, "sdz", "67:0", 0)+"/removable", "1")
	floppy := f.block("sys/devices/platform/floppy.0", "fd0", "2:0", 0)
	f.write(floppy+"/removable", "1")
	return f
}

func TestDriveTopologyFirmwareOnlyBackplane(t *testing.T) {
	t.Parallel()
	records := collectFixture(t, buildMixedHost(t), nil)
	backplane := requireRecord(t, records, "enclosure/5d0946600aa0b0c0", (*v1.Record).GetEnclosure)
	if len(backplane.GetProcessors()) != 0 || backplane.GetSlotCount() != 2 ||
		!slices.Equal(backplane.GetMergeEvidence(), []string{firmwareOnlyEvidence}) {
		t.Fatalf("backplane without SES: %v", backplane)
	}
	if n := countRecords(records, "slot/5d0946600aa0b0c0/"); n != 2 {
		t.Fatalf("empty bays were invented for a backplane without SES: %d slots", n)
	}
	slot := slotRecord(t, records, "slot/5d0946600aa0b0c0/b5")
	if slot.GetDriveKey() != "wwn:naa.5000c50011110001" ||
		slot.GetSlotNumberSource() != v1.SlotNumberSource_SLOT_NUMBER_SOURCE_FIRMWARE {
		t.Fatalf("firmware bay slot: %v", slot)
	}
}

func TestDriveTopologyRAIDPassthroughAndRemovableDevices(t *testing.T) {
	t.Parallel()
	records := collectFixture(t, buildMixedHost(t), nil)
	for i := range 2 {
		key := "wwn:naa.5002538e0000000" + strconv.Itoa(i)
		drive := driveRecord(t, records, key)
		if drive.GetDrive().GetTransport() != v1.DriveTransport_DRIVE_TRANSPORT_UNSPECIFIED ||
			drive.GetPaths()[0].GetHostDriver() != "megaraid_sas" ||
			diskRecord(t, records, "sdr"+strconv.Itoa(i)).RaidController != nil {
			t.Fatalf("RAID passthrough SSD: %v", drive)
		}
		for id, record := range records {
			if record.GetDriveSlot().GetDriveKey() == key {
				t.Fatalf("passthrough SSD has an invented slot %s", id)
			}
		}
	}
	if strings.Contains(limitationsOf(records), "behind RAID controllers") {
		t.Fatal("passthrough drives were reported as hidden")
	}
	reader := diskRecord(t, records, "sdz")
	if !reader.GetRemovable() || reader.SizeBytes == nil || reader.GetSizeBytes() != 0 ||
		reader.GetDrive().GetTransport() != v1.DriveTransport_DRIVE_TRANSPORT_USB {
		t.Fatalf("USB card reader: %v", reader)
	}
	floppy := diskRecord(t, records, "fd0")
	if !floppy.GetRemovable() || floppy.SizeBytes == nil || floppy.GetSizeBytes() != 0 || floppy.GetDrive() != nil {
		t.Fatalf("empty floppy drive must be a measured zero-size device, not a drive: %v", floppy)
	}
}
