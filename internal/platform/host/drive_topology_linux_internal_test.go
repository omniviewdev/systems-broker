//go:build linux

package host

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/ses"
)

const (
	shelfID            = 0x5003048001c0ffee
	shelfConfiguration = "0100003400000001010001245003048001c0ffee4558414d504c45205348454c462d34534c4f5420202020203030303101040004536c6f74"
	shelfStatus        = "02000018000000010000000001000000010002000500000001000020"
	shelfDescriptors   = "07000045000000010000001141727261792044657669636520536c6f7400000007536c6f7420303000000007536c6f7420303100000007536c6f7420303200000007536c6f74203033"
	shelfAdditional    = "0a00009400000001162200010100000000000c005003048001c0ffee5000c500a1b2c3010000000000000000162200020100000100000c005003048001c0ffee5000c500a1b2c3020000000000000000162200030100000200000c005003048001c0ffee00000000000000000000000000000000162200040100000300000c005003048001c0ffee5000c500a1b2c3040000000000000000"
)

func vpdSerial(serial string) []byte {
	return append([]byte{0, 0x80, 0, byte(len(serial))}, serial...)
}

const sataKey = "wwn:naa.5000c500b1b2c3d4"

func TestDriveTopologyDirectSATAHostAndLayers(t *testing.T) {
	t.Parallel()
	records := collectFixture(t, buildSATAHost(t), &fakeSES{})
	requireSATADrive(t, records)
	requireBlockLayers(t, records)
	if countRecords(records, driveRecordPrefix) != 1 || countRecords(records, enclosureRecordPrefix) != 0 ||
		countRecords(records, slotRecordPrefix) != 0 {
		t.Fatal("software layers or a host without enclosures produced drive or slot records")
	}
}

// buildSATAHost creates an AHCI disk with a partition held by LVM, an md
// array and a ZFS volume.
func buildSATAHost(t *testing.T) *sysfsFixture {
	t.Helper()
	f := newSysfsFixture(t)
	host := f.scsiHost(f.pci("0000:00:17.0")+"/ata3", 2, "ahci")
	device := f.scsiDevice(host, "2:0:0:0", 0, map[string]string{
		"vendor": "ATA     ", "model": "ST4000DM004-2CV1", "wwid": "naa.5000c500b1b2c3d4", "state": "running",
	})
	f.writeBytes(device+"/vpd_pg80", vpdSerial("  ZDH1ABCD"))
	f.write(device+"/scsi_generic/sg0/dev", "21:0")
	sdd := f.block(device, "sdd", "8:48", 7814037168)
	sdd1 := f.partition(sdd, "sdd1", "8:49", 1)
	dm := f.block("", "dm-0", "253:0", 4096)
	f.write(dm+"/dm/name", "vg0-root")
	f.write(dm+"/dm/uuid", "LVM-0123456789abcdef0123456789abcdefABCDEFGHABCDEFGHABCDEFGHABCDEFGH")
	f.stack(sdd1, dm)
	f.block("", "md127", "9:127", 2048)
	f.block("", "zd0", "230:0", 2048)
	f.devLink("disk/by-path/pci-0000:00:17.0-ata-3", "sdd")
	f.devLink("disk/by-path/pci-0000:00:17.0-ata-3.0", "sdd")
	f.devLink("disk/by-path/pci-0000:00:17.0-ata-3-part1", "sdd1")
	f.devLink("md/data", "md127")
	f.devLink("zvol/tank/vms/vm-100-disk-0", "zd0")
	f.devLink("zvol/tank/vms/vm-100-disk-0-part1", "zd0p1")
	return f
}

func requireSATADrive(t *testing.T, records map[string]*v1.Record) {
	t.Helper()
	drive := driveRecord(t, records, sataKey)
	ref := drive.GetDrive()
	if ref.GetStrength() != v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_WWN || ref.GetSerial() != "ZDH1ABCD" ||
		ref.GetVendor() != "ATA" || ref.GetModel() != "ST4000DM004-2CV1" ||
		ref.GetTransport() != v1.DriveTransport_DRIVE_TRANSPORT_SATA || len(drive.GetPaths()) != 1 {
		t.Fatalf("SATA drive: %v", drive)
	}
	path := drive.GetPaths()[0]
	if path.GetBlockDevice() != "sdd" || path.GetByPath() != "pci-0000:00:17.0-ata-3" ||
		path.GetHostDriver() != "ahci" || path.GetControllerPci() != "0000:00:17.0" || path.GetState() != "running" ||
		path.SasAddress != nil {
		t.Fatalf("SATA path: %v", path)
	}
}

func requireBlockLayers(t *testing.T, records map[string]*v1.Record) {
	t.Helper()
	disk := diskRecord(t, records, "sdd")
	if disk.GetMajor() != 8 || disk.GetMinor() != 48 || disk.GetSizeBytes() != 7814037168*512 ||
		disk.GetLogicalBlockBytes() != 512 || disk.GetPhysicalBlockBytes() != 4096 || disk.GetDrive().GetKey() != sataKey ||
		len(disk.GetPartitions()) != 1 || disk.GetMedium() != v1.DiskMedium_DISK_MEDIUM_HDD {
		t.Fatalf("SATA disk: %v", disk)
	}
	partition := disk.GetPartitions()[0]
	if partition.GetName() != "sdd1" || partition.GetNumber() != 1 || partition.GetStartBytes() != 2048*512 ||
		!slices.Equal(partition.GetHolders(), []string{"dm-0"}) {
		t.Fatalf("partition: %v", partition)
	}
	layer := diskRecord(t, records, "dm-0")
	if !layer.GetVirtualDevice() || layer.GetDeviceMapperName() != "vg0-root" ||
		!strings.HasPrefix(layer.GetDeviceMapperUuid(), "LVM-") || !slices.Equal(layer.GetSlaves(), []string{"sdd1"}) ||
		layer.GetDrive() != nil {
		t.Fatalf("device-mapper layer: %v", layer)
	}
	if diskRecord(t, records, "md127").GetMdName() != "data" ||
		diskRecord(t, records, "zd0").GetZvolName() != "tank/vms/vm-100-disk-0" {
		t.Fatal("md or zvol names missing")
	}
}

// buildSingleShelf creates an mpt3sas HBA, one expander, drives in slots 0, 1
// and 3 and an enclosure processor whose kernel components link them.
func buildSingleShelf(t *testing.T, removeSlot3 bool) (*sysfsFixture, *fakeSES) {
	t.Helper()
	f := newSysfsFixture(t)
	host := f.scsiHost(f.pci("0000:00:03.0", "0000:03:00.0"), 6, "mpt3sas")
	expander := f.sasNode(host, "expander-6:0", 0x500304800a0b1c3f, nil)
	components := make([]fixtureComponent, 0, 4)
	for slot, name := range []string{"sdb", "sdc", "", "sdd"} {
		component := fixtureComponent{name: "Slot 0" + string(rune('0'+slot)), slot: slot}
		if name != "" && (!removeSlot3 || slot != 3) {
			address := uint64(0x5000c500a1b2c301 + slot)
			end := f.sasNode(expander, "end_device-6:0:"+string(rune('1'+slot)), address, map[string]string{
				"enclosure_identifier": "0x5003048001c0ffee", "bay_identifier": string(rune('0' + slot)),
			})
			scsi := "6:0:" + string(rune('1'+slot)) + ":0"
			device := f.scsiDevice(end, scsi, 0, map[string]string{
				"vendor": "SEAGATE", "model": "ST12000NM0027", "wwid": "naa.5000c500a1b2c3e" + string(rune('1'+slot)),
			})
			f.writeBytes(device+"/vpd_pg80", vpdSerial("ZJV0000"+string(rune('1'+slot))))
			f.write(device+"/scsi_generic/sg"+string(rune('0'+slot))+"/dev", "21:"+string(rune('0'+slot)))
			f.block(device, name, "8:"+string(rune('0'+slot)), 1000)
			component.device = device
		}
		components = append(components, component)
	}
	f.processor(f.sasNode(expander, "end_device-6:0:24", 0x500304800a0b1c3e, nil), "6:0:24:0", "sg4", "21:4",
		shelfID, components...)
	return f, &fakeSES{pages: map[string]map[ses.Page][]byte{"sg4": sesPages(
		mustFixtureHex(t, shelfConfiguration), mustFixtureHex(t, shelfStatus),
		mustFixtureHex(t, shelfDescriptors), mustFixtureHex(t, shelfAdditional),
	)}}
}

func TestDriveTopologySinglePathShelfWithSES(t *testing.T) {
	t.Parallel()
	f, fake := buildSingleShelf(t, false)
	records := collectFixture(t, f, fake)
	enclosure := requireRecord(t, records, "enclosure/5003048001c0ffee", (*v1.Record).GetEnclosure)
	if enclosure.GetLogicalIdentifier() != shelfID || enclosure.GetProduct() != "SHELF-4SLOT" ||
		enclosure.GetSlotCount() != 4 || len(enclosure.GetProcessors()) != 1 {
		t.Fatalf("enclosure: %v", enclosure)
	}
	processor := enclosure.GetProcessors()[0]
	if processor.GetRead() != v1.EnclosureRead_ENCLOSURE_READ_COMPLETE || processor.GetGenericDevice() != "sg4" ||
		processor.GetHostDriver() != "mpt3sas" || processor.GetGeneration() != 1 || processor.GetBehindRaidController() {
		t.Fatalf("processor: %v", processor)
	}
	if got := fake.commands(); !slices.Equal(got, []string{"sg4:1", "sg4:2", "sg4:7", "sg4:10"}) {
		t.Fatalf("SES commands must go once per page to the enclosure processor only: %v", got)
	}
	for slot, want := range []struct {
		drive     string
		occupancy v1.SlotOccupancy
		identify  bool
		requested bool
	}{
		{"wwn:naa.5000c500a1b2c3e1", v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED, false, false},
		{"wwn:naa.5000c500a1b2c3e2", v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED, true, false},
		{"", v1.SlotOccupancy_SLOT_OCCUPANCY_EMPTY, false, false},
		{"wwn:naa.5000c500a1b2c3e4", v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED, false, true},
	} {
		s := slotRecord(t, records, "slot/5003048001c0ffee/n"+string(rune('0'+slot)))
		if s.GetDriveKey() != want.drive || s.GetOccupancy() != want.occupancy || s.GetIdentify() != want.identify ||
			s.GetFaultRequested() != want.requested || s.GetSlotNumber() != uint32(slot) ||
			s.GetSlotNumberSource() != v1.SlotNumberSource_SLOT_NUMBER_SOURCE_SES ||
			s.GetLabel() != "Slot 0"+string(rune('0'+slot)) || len(s.GetConflicts()) != 0 {
			t.Fatalf("slot %d: %v", slot, s)
		}
		if want.drive != "" && s.GetJoin() != v1.SlotJoin_SLOT_JOIN_SAS_ADDRESS {
			t.Fatalf("slot %d joined by %v, want SAS address", slot, s.GetJoin())
		}
	}
	drive := driveRecord(t, records, "wwn:naa.5000c500a1b2c3e1")
	path := drive.GetPaths()[0]
	if drive.GetDrive().GetTransport() != v1.DriveTransport_DRIVE_TRANSPORT_SAS ||
		path.GetSasAddress() != 0x5000c500a1b2c301 ||
		!slices.Equal(path.GetExpanderSasAddresses(), []uint64{0x500304800a0b1c3f}) ||
		path.GetFirmwareEnclosureIdentifier() != shelfID ||
		path.GetFirmwareBay() != 0 ||
		path.FirmwareBay == nil {
		t.Fatalf("SAS path evidence: %v", path)
	}
	if !strings.Contains(limitationsOf(records), "EIIOE") {
		t.Fatal("element index defect was not reported")
	}
}

func TestDriveTopologySysfsOnlySlotsHaveNoInventedState(t *testing.T) {
	t.Parallel()
	f, _ := buildSingleShelf(t, false)
	records := collectFixture(t, f, nil)
	enclosure := requireRecord(t, records, "enclosure/5003048001c0ffee", (*v1.Record).GetEnclosure)
	processor := enclosure.GetProcessors()[0]
	if processor.GetRead() != v1.EnclosureRead_ENCLOSURE_READ_NOT_GRANTED || processor.Generation != nil {
		t.Fatalf("passive processor claims an SES read: %v", processor)
	}
	// Kernel slots and HBA bays agree for every linked drive: one scale, "b".
	if enclosure.GetSlotNumberSource() != v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL_AND_FIRMWARE ||
		enclosure.GetSlotCount() != 4 {
		t.Fatalf("passive enclosure scale: %v", enclosure)
	}
	empty := slotRecord(t, records, "slot/5003048001c0ffee/b2")
	if empty.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_UNSPECIFIED ||
		empty.GetStatus() != v1.ElementStatus_ELEMENT_STATUS_UNSPECIFIED ||
		empty.Identify != nil ||
		empty.FaultSensed != nil ||
		empty.GetSlotNumberSource() != v1.SlotNumberSource_SLOT_NUMBER_SOURCE_KERNEL_AND_FIRMWARE {
		t.Fatalf("an unlinked slot without SES data must stay unknown: %v", empty)
	}
	occupied := slotRecord(t, records, "slot/5003048001c0ffee/b3")
	if occupied.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED ||
		occupied.GetDriveKey() != "wwn:naa.5000c500a1b2c3e4" ||
		occupied.GetJoin() != v1.SlotJoin_SLOT_JOIN_KERNEL_LINK_AND_FIRMWARE_BAY {
		t.Fatalf("agreed slot: %v", occupied)
	}
	if !strings.Contains(limitationsOf(records), "not granted") {
		t.Fatal("passive collection did not report that enclosure queries are not granted")
	}
}

func TestDriveTopologyFailedDriveRemovedByKernel(t *testing.T) {
	t.Parallel()
	f, fake := buildSingleShelf(t, true)
	status := mustFixtureHex(t, shelfStatus)
	status[24], status[27] = 0x02, 0x40 // slot 3: critical, fault sensed
	fake.pages["sg4"][ses.PageStatus] = status
	records := collectFixture(t, f, fake)
	failed := slotRecord(t, records, "slot/5003048001c0ffee/n3")
	if failed.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_NO_OS_DEVICE ||
		failed.GetStatus() != v1.ElementStatus_ELEMENT_STATUS_CRITICAL || !failed.GetFaultSensed() ||
		failed.DriveKey != nil || !slices.Equal(failed.GetSasAddresses(), []uint64{0x5000c500a1b2c304}) {
		t.Fatalf("failed, removed drive: %v", failed)
	}
	if empty := slotRecord(
		t,
		records,
		"slot/5003048001c0ffee/n2",
	); empty.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_EMPTY {
		t.Fatalf("empty slot: %v", empty)
	}
}

// buildDualShelf creates two HBAs, two expanders and two processors of one
// shelf. Each drive has one path through each expander.
func buildDualShelf(t *testing.T, idA, idB uint64, multipath bool) (*sysfsFixture, *fakeSES) {
	t.Helper()
	f := newSysfsFixture(t)
	fake := &fakeSES{pages: map[string]map[ses.Page][]byte{}}
	wwns := []string{"naa.5000c500a1b2c301", "naa.5000c500a1b2d301"}
	paths := [][2]string{{"sdb", "sdc"}, {"sdd", "sde"}}
	devices := [2][]string{}
	for side, bdf := range []string{"0000:03:00.0", "0000:04:00.0"} {
		hostNumber := 6 + side
		prefix := string(rune('6'+side)) + ":0"
		host := f.scsiHost(f.pci("0000:00:03.0", bdf), hostNumber, "mpt3sas")
		expander := f.sasNode(host, "expander-"+prefix, 0x500304800a0b1c3f+uint64(side)<<8, nil)
		components := make([]fixtureComponent, 0, len(wwns))
		addresses := make([]uint64, 0, len(wwns))
		for slot, wwn := range wwns {
			address := uint64(0x5000c500a1b2c302+side) + uint64(slot)<<8
			addresses = append(addresses, address)
			target := prefix + ":" + string(rune('1'+slot))
			end := f.sasNode(expander, "end_device-"+target, address, nil)
			device := f.scsiDevice(end, target+":0", 0, map[string]string{
				"vendor": "SEAGATE", "model": "ST12000NM0027", "wwid": wwn, "state": "running",
			})
			f.writeBytes(device+"/vpd_pg80", vpdSerial("ZJV1000"+string(rune('1'+slot))))
			name := paths[slot][side]
			devices[slot] = append(devices[slot], f.block(device, name, "8:"+strconv.Itoa(side+2*slot), 1000))
			components = append(
				components,
				fixtureComponent{name: "Slot 0" + string(rune('0'+slot)), slot: slot, device: device},
			)
		}
		generic := "sg" + string(rune('4'+side))
		id := []uint64{idA, idB}[side]
		f.processor(f.sasNode(expander, "end_device-"+prefix+":24", 0x500304800a0b1c3e+uint64(side)<<8, nil),
			prefix+":24:0", generic, "21:"+string(rune('4'+side)), id, components...)
		fake.pages[generic] = sesPages(sesConfiguration(id, 2), sesStatus([4]byte{1}, [4]byte{1}),
			sesLabels("Slot 00", "Slot 01"), sesAdditional(addresses...))
	}
	if multipath {
		for slot := range wwns {
			dm := f.block("", "dm-"+string(rune('0'+slot)), "253:"+string(rune('0'+slot)), 1000)
			f.write(dm+"/dm/name", "mpath"+string(rune('a'+slot)))
			f.write(dm+"/dm/uuid", "mpath-3"+strings.TrimPrefix(wwns[slot], "naa."))
			for _, path := range devices[slot] {
				f.stack(path, dm)
			}
		}
	}
	return f, fake
}

func TestDriveTopologyDualPathShelfIsOneDriveAndOneEnclosure(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		evidence  string
		idA, idB  uint64
		multipath bool
	}{
		{"shared-id-multipath", "equal enclosure logical identifier", shelfID, shelfID, true},
		{"shared-id-raw-paths", "equal enclosure logical identifier", shelfID, shelfID, false},
		{"per-expander-ids", "processors share at least two drives", shelfID, shelfID + 1, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f, fake := buildDualShelf(t, test.idA, test.idB, test.multipath)
			records := collectFixture(t, f, fake)
			requireOneDualPathDrive(t, records, test.multipath)
			requireOneDualProcessorShelf(t, records, test.evidence, test.idA == test.idB)
		})
	}
}

func requireOneDualPathDrive(t *testing.T, records map[string]*v1.Record, multipath bool) {
	t.Helper()
	if n := countRecords(records, driveRecordPrefix); n != 2 {
		t.Fatalf("two dual-path drives produced %d drive records", n)
	}
	drive := driveRecord(t, records, "wwn:naa.5000c500a1b2c301")
	names := make([]string, 0, len(drive.GetPaths()))
	for _, path := range drive.GetPaths() {
		names = append(names, path.GetBlockDevice())
	}
	if !slices.Equal(names, []string{"sdb", "sdc"}) || len(drive.GetIdentityConflicts()) != 0 {
		t.Fatalf("one drive on two paths: %v", drive)
	}
	if multipath != slices.Equal(drive.GetMultipathDevices(), []string{"dm-0"}) {
		t.Fatalf("multipath devices: %v", drive.GetMultipathDevices())
	}
	for _, name := range names {
		if diskRecord(t, records, name).GetDrive().GetKey() != "wwn:naa.5000c500a1b2c301" {
			t.Fatalf("path %s does not join the merged drive", name)
		}
	}
}

func requireOneDualProcessorShelf(t *testing.T, records map[string]*v1.Record, evidence string, sharedID bool) {
	t.Helper()
	if n := countRecords(records, enclosureRecordPrefix); n != 1 {
		t.Fatalf("two processors of one shelf produced %d enclosures", n)
	}
	enclosure := requireRecord(t, records, "enclosure/5003048001c0ffee", (*v1.Record).GetEnclosure)
	if len(enclosure.GetProcessors()) != 2 || enclosure.GetSlotCount() != 2 ||
		!slices.Equal(enclosure.GetMergeEvidence(), []string{evidence}) {
		t.Fatalf("merged enclosure: %v", enclosure)
	}
	if sharedID != (enclosure.LogicalIdentifier != nil) {
		t.Fatal("logical identifier reported although processors disagree")
	}
	slot := slotRecord(t, records, "slot/5003048001c0ffee/n0")
	if slot.GetDriveKey() != "wwn:naa.5000c500a1b2c301" ||
		slot.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED ||
		len(slot.GetSasAddresses()) != 2 || len(slot.GetConflicts()) != 0 {
		t.Fatalf("merged slot keeps both path addresses as evidence: %v", slot)
	}
}

// buildNVMeHost models two NVMe controllers with one namespace each.
func buildNVMeHost(t *testing.T) *sysfsFixture {
	t.Helper()
	f := newSysfsFixture(t)
	for i, test := range []struct{ bdf, serial, wwid string }{
		{"0000:81:00.0", "S4EVNF0M123456", "eui.0025385b71b0a1b2"},
		{"0000:82:00.0", "PHLJ9876", "nvme.8086-50484c4a39383736-494e54454c-00000001"},
	} {
		controller := f.pci("0000:00:1d.0", test.bdf) + "/nvme/nvme" + string(rune('0'+i))
		f.subsystem(controller, "nvme")
		f.write(controller+"/serial", test.serial+"      ")
		f.write(controller+"/model", "Example NVMe SSD 1TB")
		name := "nvme" + string(rune('0'+i)) + "n1"
		namespace := controller + "/" + name
		f.link(namespace+"/device", controller)
		f.subsystem(namespace, "block")
		f.write(namespace+"/dev", "259:"+string(rune('0'+i)))
		f.write(namespace+"/size", "2000409264")
		f.write(namespace+"/queue/rotational", "0")
		f.write(namespace+"/wwid", test.wwid)
		f.link("sys/block/"+name, namespace)
		f.devLink("disk/by-path/pci-"+test.bdf+"-nvme-1", name)
	}
	return f
}

func TestDriveTopologyNVMeHost(t *testing.T) {
	t.Parallel()
	f := buildNVMeHost(t)
	records := collectFixture(t, f, nil)
	// Namespace identifiers (EUI-64, NGUID) identify namespaces, not drives.
	strong := driveRecord(t, records, "serial::Example NVMe SSD 1TB:S4EVNF0M123456")
	if strong.GetDrive().GetTransport() != v1.DriveTransport_DRIVE_TRANSPORT_NVME || strong.GetDrive().Wwn != nil ||
		strong.GetDrive().GetSerial() != "S4EVNF0M123456" || strong.GetDrive().Vendor != nil ||
		strong.GetPaths()[0].GetControllerPci() != "0000:81:00.0" {
		t.Fatalf("NVMe drive: %v", strong)
	}
	// The kernel's synthesized "nvme." identifier embeds the serial and is not a WWN.
	weak := driveRecord(t, records, "serial::Example NVMe SSD 1TB:PHLJ9876")
	if weak.GetDrive().Wwn != nil ||
		weak.GetDrive().GetStrength() != v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_SERIAL {
		t.Fatalf("synthesized NVMe identifier treated as WWN: %v", weak)
	}
	if diskRecord(t, records, "nvme0n1").GetMedium() != v1.DiskMedium_DISK_MEDIUM_SSD {
		t.Fatal("NVMe medium")
	}
}

func TestDriveTopologyRAIDControllers(t *testing.T) {
	t.Parallel()
	f := newSysfsFixture(t)
	// HPE Smart Array: one passthrough drive with path_info, one logical drive,
	// and an enclosure processor that sees a drive the controller hides.
	hpsa := f.scsiHost(f.pci("0000:5c:00.0"), 6, "hpsa")
	physical := f.scsiDevice(hpsa, "6:0:1:0", 0, map[string]string{
		"vendor": "HP", "model": "EG0600FBVFP", "wwid": "naa.5000c5007f3e1a2b", "raid_level": "N/A",
		"path_info": "[6:0:1:0]          Direct-Access     PORT: 1I BOX: 1 BAY: 7 Active",
	})
	f.block(physical, "sda", "8:0", 1000)
	logical := f.scsiDevice(hpsa, "6:1:0:0", 0, map[string]string{
		"vendor": "HP", "model": "LOGICAL VOLUME", "wwid": "naa.600508b1001c5a7e", "raid_level": "RAID 1(ADM)",
		"path_info": "[6:1:0:0]   Direct-Access     Active",
	})
	f.block(logical, "sdb", "8:16", 1000)
	f.processor(hpsa, "6:0:0:0", "sg9", "21:9", 0x51402ec001c2d3e0,
		fixtureComponent{name: "0", slot: 0, device: physical}, fixtureComponent{name: "1", slot: 1})
	// Broadcom MegaRAID: a virtual drive on a logical channel hides its members.
	megaraid := f.scsiHost(f.pci("0000:65:00.0"), 0, "megaraid_sas")
	f.block(
		f.scsiDevice(megaraid, "0:2:0:0", 0, map[string]string{"vendor": "AVAGO", "model": "MR9361-8i"}),
		"sdc",
		"8:32",
		1000,
	)
	fake := &fakeSES{pages: map[string]map[ses.Page][]byte{"sg9": sesPages(
		sesConfiguration(0x51402ec001c2d3e0, 2), sesStatus([4]byte{1}, [4]byte{1}),
		sesLabels("Bay 7", "Bay 8"), sesAdditional(0x5000c5007f3e1a29, 0x5000c5007f3e9999),
	)}}
	records := collectFixture(t, f, fake)

	drive := driveRecord(t, records, "wwn:naa.5000c5007f3e1a2b")
	path := drive.GetPaths()[0]
	if path.GetControllerPort() != "1I" || path.GetControllerBox() != 1 || path.GetControllerBay() != 7 ||
		path.GetHostDriver() != "hpsa" || drive.GetDrive().GetTransport() != v1.DriveTransport_DRIVE_TRANSPORT_UNSPECIFIED {
		t.Fatalf("passthrough drive behind HPE controller: %v", drive)
	}
	for _, name := range []string{"sdb", "sdc"} {
		disk := diskRecord(t, records, name)
		if disk.GetDrive() != nil || disk.RaidController == nil {
			t.Fatalf("RAID logical volume %s reported as a drive: %v", name, disk)
		}
	}
	if countRecords(records, driveRecordPrefix) != 1 {
		t.Fatal("a RAID logical volume produced a physical drive")
	}
	// The passthrough drive has no evidence for either slot, so neither slot
	// can be proven hidden: it may hold the passthrough drive.
	for _, id := range []string{"slot/51402ec001c2d3e0/n0", "slot/51402ec001c2d3e0/n1"} {
		if slot := slotRecord(t, records, id); slot.DriveKey != nil ||
			slot.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_UNSPECIFIED {
			t.Fatalf("%s behind a controller with an unplaced passthrough drive: %v", id, slot)
		}
	}
	if !strings.Contains(limitationsOf(records), "behind RAID controllers") {
		t.Fatal("hidden drives were not reported")
	}
}

// buildVirtioHost models a guest with virtio-blk disks; udev holds the serials.
func buildVirtioHost(t *testing.T) *sysfsFixture {
	t.Helper()
	f := newSysfsFixture(t)
	// link is the udev by-id symlink line; vdf's names another serial and vdg
	// has none, so neither udev serial is trusted.
	for i, test := range []struct{ name, bdf, serial, link string }{
		{"vda", "0000:00:05.0", "", ""}, {"vdb", "0000:00:06.0", "VM-DISK-01", "S:disk/by-id/virtio-VM-DISK-01"},
		{"vdc", "0000:00:07.0", "CLONE", "S:disk/by-id/virtio-CLONE"},
		{"vdd", "0000:00:08.0", "CLONE", "S:disk/by-id/virtio-CLONE"}, {"vde", "", "", ""},
		{"vdf", "0000:00:09.0", "STALE", "S:disk/by-id/virtio-OTHER"}, {"vdg", "0000:00:0a.0", "BARE", ""},
	} {
		parent := "sys/devices/platform/virtio-mmio.0"
		if test.bdf != "" {
			parent = f.pci(test.bdf)
		}
		virtio := parent + "/virtio" + string(rune('0'+i))
		f.subsystem(virtio, "virtio")
		disk := f.block(virtio, test.name, "254:"+strconv.Itoa(i*16), 1000)
		// Reading the sysfs serial sends VIRTIO_BLK_T_GET_ID to the device; the
		// serial comes from udev's copy. A read of the attribute would see "SYSFS".
		f.write(disk+"/serial", "SYSFS")
		if test.serial != "" {
			f.write("run/udev/data/b254:"+strconv.Itoa(i*16),
				test.link+"\nE:ID_SERIAL="+test.serial+"\nE:ID_PATH=pci-"+test.bdf)
		}
		if test.bdf != "" {
			f.devLink("disk/by-path/pci-"+test.bdf, test.name)
		}
	}
	return f
}

func TestDriveTopologyVirtioIdentity(t *testing.T) {
	t.Parallel()
	f := buildVirtioHost(t)
	records := collectFixture(t, f, nil)
	for key, strength := range map[string]v1.DriveIdentityStrength{
		"path:pci-0000:00:05.0": v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_PATH,
		"serial:::VM-DISK-01":   v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_SERIAL,
		"path:pci-0000:00:07.0": v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_PATH,
		"path:pci-0000:00:08.0": v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_PATH,
		"kernel:vde":            v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_KERNEL_NAME,
		"path:pci-0000:00:09.0": v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_PATH,
		"path:pci-0000:00:0a.0": v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_PATH,
	} {
		drive := driveRecord(t, records, key)
		if drive.GetDrive().GetStrength() != strength ||
			drive.GetDrive().GetTransport() != v1.DriveTransport_DRIVE_TRANSPORT_VIRTIO {
			t.Fatalf("%s: %v", key, drive)
		}
	}
	// The reported serial stays as evidence, but it no longer keys the drive.
	clone := driveRecord(t, records, "path:pci-0000:00:07.0")
	if clone.GetDrive().GetSerial() != "CLONE" || len(clone.GetIdentityConflicts()) != 1 || len(clone.GetPaths()) != 1 {
		t.Fatalf("cloned serial merged two drives: %v", clone)
	}
	for _, key := range []string{"path:pci-0000:00:09.0", "path:pci-0000:00:0a.0"} {
		if serial := driveRecord(t, records, key).GetDrive().Serial; serial != nil {
			t.Fatalf("%s: udev serial %q without its by-id link", key, *serial)
		}
	}
	if countRecords(records, driveRecordPrefix) != 7 {
		t.Fatal("virtio disks were merged or dropped")
	}
}

func TestDriveTopologySESFailuresKeepSysfsEvidence(t *testing.T) {
	t.Parallel()
	shelf := mustFixtureHex(t, shelfConfiguration)
	oversized := append(append([]byte(nil), shelf...), make([]byte, 16)...)
	oversized[2], oversized[3] = 0xff, 0xff
	for _, test := range []struct {
		name   string
		mutate func(*fakeSES, *sysfsFixture)
		read   v1.EnclosureRead
	}{
		{"truncated-configuration", func(s *fakeSES, _ *sysfsFixture) {
			s.pages["sg4"][ses.PageConfiguration] = shelf[:20]
		}, v1.EnclosureRead_ENCLOSURE_READ_MALFORMED},
		{"oversized-configuration", func(s *fakeSES, _ *sysfsFixture) {
			s.pages["sg4"][ses.PageConfiguration] = oversized
		}, v1.EnclosureRead_ENCLOSURE_READ_MALFORMED},
		{"changed-generation", func(s *fakeSES, _ *sysfsFixture) {
			status := mustFixtureHex(t, shelfStatus)
			status[7] = 2
			s.pages["sg4"][ses.PageStatus] = status
		}, v1.EnclosureRead_ENCLOSURE_READ_CHANGED},
		{"malformed-additional", func(s *fakeSES, _ *sysfsFixture) {
			s.pages["sg4"][ses.PageAdditionalStatus] = s.pages["sg4"][ses.PageAdditionalStatus][:40]
		}, v1.EnclosureRead_ENCLOSURE_READ_PARTIAL},
		{"permission", func(s *fakeSES, _ *sysfsFixture) {
			s.openErr = map[string]error{"sg4": errFixturePermission}
		}, v1.EnclosureRead_ENCLOSURE_READ_PERMISSION_DENIED},
		{"timeout", func(s *fakeSES, _ *sysfsFixture) {
			s.errs = map[string]map[ses.Page]error{"sg4": pageError(ses.PageStatus, ses.ErrTimeout)}
		}, v1.EnclosureRead_ENCLOSURE_READ_TIMEOUT},
		{"device-error", func(s *fakeSES, _ *sysfsFixture) {
			s.errs = map[string]map[ses.Page]error{"sg4": pageError(ses.PageConfiguration, ses.ErrDevice)}
		}, v1.EnclosureRead_ENCLOSURE_READ_DEVICE_ERROR},
		{"node-reassigned", func(s *fakeSES, f *sysfsFixture) {
			s.onOpen = func(string) {
				f.write("sys/devices/pci0000:00/0000:00:03.0/0000:03:00.0/host6/port-6:0/expander-6:0/"+
					"port-6:0:24/end_device-6:0:24/target6:0:24/6:0:24:0/scsi_generic/sg4/dev", "21:9")
			}
		}, v1.EnclosureRead_ENCLOSURE_READ_NODE_MISMATCH},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f, fake := buildSingleShelf(t, false)
			test.mutate(fake, f)
			records := collectFixture(t, f, fake)
			enclosure := requireRecord(t, records, "enclosure/5003048001c0ffee", (*v1.Record).GetEnclosure)
			if read := enclosure.GetProcessors()[0].GetRead(); read != test.read {
				t.Fatalf("read state %v, want %v", read, test.read)
			}
			requireSESFallback(t, records)
		})
	}
}

// pageError fails one page of one processor.
func pageError(page ses.Page, err error) map[ses.Page]error {
	errs := make(map[ses.Page]error, 1)
	errs[page] = err
	return errs
}

// requireSESFallback checks that a failed or partial SES read never invents
// slot state: without a decoded page 10 only HBA firmware bays (on their own
// scale) name drives, and SES slot numbers are not reused for other scales.
func requireSESFallback(t *testing.T, records map[string]*v1.Record) {
	t.Helper()
	if !strings.Contains(limitationsOf(records), "not read completely") {
		t.Fatal("failed SES read was not reported")
	}
	for id, slot := range slotsOf(records) {
		key := id[strings.LastIndexByte(id, '/')+1:]
		if key[0] == 'n' {
			t.Fatalf("%s: an SES slot number without page 10", id)
		}
		if slot.DriveKey != nil && (key[0] != 'b' ||
			slot.GetJoin() != v1.SlotJoin_SLOT_JOIN_KERNEL_LINK_AND_FIRMWARE_BAY &&
				slot.GetJoin() != v1.SlotJoin_SLOT_JOIN_FIRMWARE_BAY) {
			t.Fatalf("%s names a drive without proof: %v", id, slot)
		}
		empty := slot.GetOccupancy() == v1.SlotOccupancy_SLOT_OCCUPANCY_EMPTY &&
			slot.GetStatus() == v1.ElementStatus_ELEMENT_STATUS_NOT_INSTALLED
		if slot.DriveKey == nil && !empty && (slot.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_UNSPECIFIED ||
			slot.GetOccupancyReason() == "") {
			t.Fatalf("failed SES read invented slot state: %v", slot)
		}
	}
}

func TestDriveTopologyOneOutstandingRequestPerProcessor(t *testing.T) {
	t.Parallel()
	f, fake := buildSingleShelf(t, false)
	fake.block = make(chan struct{})
	c := newDriveCollector(f.roots(), fake)
	first := collectFixtureBatch(t, c, 700*time.Millisecond)
	if read := processorRead(t, first); read != v1.EnclosureRead_ENCLOSURE_READ_TIMEOUT {
		t.Fatalf("stalled processor: %v", read)
	}
	second := collectFixtureBatch(t, c, 700*time.Millisecond)
	if read := processorRead(t, second); read != v1.EnclosureRead_ENCLOSURE_READ_BUSY {
		t.Fatalf("second request queued behind a stalled processor: %v", read)
	}
	if got := fake.commands(); len(got) != 1 {
		t.Fatalf("commands while the processor was stalled: %v", got)
	}
	close(fake.block)
	deadline := time.Now().Add(5 * time.Second)
	for {
		third := collectFixtureBatch(t, c, 2*time.Second)
		read := processorRead(t, third)
		if read == v1.EnclosureRead_ENCLOSURE_READ_COMPLETE {
			break
		}
		if read != v1.EnclosureRead_ENCLOSURE_READ_BUSY || time.Now().After(deadline) {
			t.Fatalf("processor did not recover: %v", read)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, command := range fake.commands() {
		if !strings.HasPrefix(command, "sg4:") {
			t.Fatalf("SES command sent to a non-enclosure device: %v", command)
		}
	}
}

func processorRead(t *testing.T, b *v1.Batch) v1.EnclosureRead {
	t.Helper()
	for _, record := range b.GetRecords() {
		if enclosure := record.GetEnclosure(); enclosure != nil {
			return enclosure.GetProcessors()[0].GetRead()
		}
	}
	t.Fatal("no enclosure record")
	return v1.EnclosureRead_ENCLOSURE_READ_UNSPECIFIED
}

// TestDriveTopologyNative reads this host's sysfs without SES commands and
// compares the result with /sys/block. Set SYSTEMS_BROKER_HOST_INTEGRATION=1.
func TestDriveTopologyNative(t *testing.T) {
	t.Parallel()
	if os.Getenv("SYSTEMS_BROKER_HOST_INTEGRATION") != "1" {
		t.Skip("set SYSTEMS_BROKER_HOST_INTEGRATION=1 to read native sysfs")
	}
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		t.Fatal(err)
	}
	b := collectFixtureBatch(t, newDriveCollector(nativeLinuxRoots(), nil), 5*time.Second)
	disks := map[string]*v1.DiskDetails{}
	for _, record := range b.GetRecords() {
		if disk := record.GetDiskDetails(); disk != nil {
			disks[disk.GetName()] = disk
		}
		if drive := record.GetPhysicalDrive(); drive != nil {
			t.Logf(
				"drive %s %v paths=%d",
				drive.GetDrive().GetKey(),
				drive.GetDrive().GetTransport(),
				len(drive.GetPaths()),
			)
		}
	}
	if len(disks) != len(entries) {
		t.Fatalf("/sys/block has %d entries, topology has %d", len(entries), len(disks))
	}
	for _, entry := range entries {
		disk := disks[entry.Name()]
		dev, readErr := os.ReadFile("/sys/block/" + entry.Name() + "/dev")
		if disk == nil || readErr != nil {
			t.Fatalf("%s missing: %v", entry.Name(), readErr)
		}
		want := strings.TrimSpace(string(dev))
		got := strconv.FormatUint(uint64(disk.GetMajor()), 10) + ":" + strconv.FormatUint(uint64(disk.GetMinor()), 10)
		if got != want {
			t.Fatalf("%s: dev %s, want %s", entry.Name(), got, want)
		}
		t.Logf("%s dev=%s size=%d partitions=%d drive=%s", entry.Name(), got, disk.GetSizeBytes(),
			len(disk.GetPartitions()), disk.GetDrive().GetKey())
	}
	t.Logf("limitations: %v", b.GetMetadata().GetLimitations())
}
