package client

import (
	"context"
	"strings"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	driveTopologyProbeID     = "host.drive-topology"
	driveTopologyMaxRecords  = 4096
	driveTopologyMaxBytes    = 512 << 10
	driveTopologyDrivePrefix = "drive/"
	driveTopologyEnclosure   = "enclosure/"
	driveTopologySlotPrefix  = "slot/"
)

// DriveTopology is one validated host.drive-topology snapshot. Serial
// numbers and WWNs in it are sensitive hardware identifiers.
type DriveTopology struct {
	// Batch is the complete reply, including partial-visibility metadata.
	Batch *v1.Batch
	// Disks lists block devices, including partitions and stacking layers.
	Disks []*v1.DiskDetails
	// Drives lists physical drives with every OS-visible path merged.
	Drives []*v1.PhysicalDrive
	// Enclosures lists shelves and backplanes with merged processors.
	Enclosures []*v1.Enclosure
	// Slots lists enclosure device slots.
	Slots []*v1.DriveSlot
}

// SlotEvidence classifies how strongly a slot names its drive.
type SlotEvidence string

const (
	// SlotEvidenceNone means the slot names no drive.
	SlotEvidenceNone SlotEvidence = "none"
	// SlotEvidenceEnclosure means the enclosure itself reported the drive's
	// SAS address for the slot (SES page 10).
	SlotEvidenceEnclosure SlotEvidence = "enclosure"
	// SlotEvidenceTwoReaders means the kernel enclosure component and the HBA
	// firmware agree. Both may read the same enclosure data, so this is not
	// proof of the printed bay label.
	SlotEvidenceTwoReaders SlotEvidence = "two-readers-agree"
	// SlotEvidenceOneReader means one reader (the HBA firmware) places the
	// drive; the number is the controller's, not verified.
	SlotEvidenceOneReader SlotEvidence = "one-reader"
)

// DriveSlotEvidence reports how strongly slot names its drive.
func DriveSlotEvidence(slot *v1.DriveSlot) SlotEvidence {
	switch {
	case slot.GetDriveKey() == "":
		return SlotEvidenceNone
	case slot.GetJoin() == v1.SlotJoin_SLOT_JOIN_SAS_ADDRESS:
		return SlotEvidenceEnclosure
	case slot.GetJoin() == v1.SlotJoin_SLOT_JOIN_KERNEL_LINK_AND_FIRMWARE_BAY:
		return SlotEvidenceTwoReaders
	default:
		return SlotEvidenceOneReader
	}
}

// Partial reports that the snapshot omits devices or fields. Absent fields
// and records then mean unknown, not empty or zero.
func (t *DriveTopology) Partial() bool {
	m := t.Batch.GetMetadata()
	return m.GetPartial() || m.EnumerationComplete != nil && !m.GetEnumerationComplete()
}

// DriveTopology reads one block topology, drive, enclosure and slot snapshot.
// The broker must be launched with drive topology authority. It never
// retries; SES pages are read at most once per enclosure processor.
func (c *Client) DriveTopology(ctx context.Context) (*DriveTopology, error) {
	batch, err := c.Call(ctx, &v1.Request{Probe: driveTopologyProbeID, Operation: v1.Operation_LIST})
	if err != nil {
		if IsUnknownProbe(err) {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support drive topology"}
		}
		return nil, err
	}
	topology, ok := projectDriveTopology(batch)
	if !ok {
		return nil, &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: "invalid drive topology result"}
	}
	return topology, nil
}

func projectDriveTopology(batch *v1.Batch) (*DriveTopology, bool) {
	if batch == nil || batch.GetMetadata() == nil || batch.GetFilesystem() != nil || batch.GetServiceControl() != nil ||
		batch.GetFilesystemObservation() != nil || len(batch.GetRecords()) > driveTopologyMaxRecords ||
		proto.Size(batch) > driveTopologyMaxBytes {
		return nil, false
	}
	t := &DriveTopology{Batch: batch}
	ids := make(map[string]bool, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		if record.GetId() == "" || ids[record.GetId()] || !t.add(record) {
			return nil, false
		}
		ids[record.GetId()] = true
	}
	// The broker names a drive only under its join rule: in at most one slot,
	// with a drive record, as OCCUPIED, without conflicts and with a join that
	// can name a drive (a kernel link alone never does).
	named := make(map[string]bool, len(t.Slots))
	for _, slot := range t.Slots {
		if !ids[slot.GetEnclosureId()] || !strings.HasPrefix(slot.GetEnclosureId(), driveTopologyEnclosure) {
			return nil, false
		}
		if key := slot.GetDriveKey(); key != "" {
			if named[key] || !ids[driveTopologyDrivePrefix+key] || len(slot.GetConflicts()) != 0 ||
				slot.GetOccupancy() != v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED ||
				slot.GetJoin() == v1.SlotJoin_SLOT_JOIN_UNSPECIFIED || slot.GetJoin() == v1.SlotJoin_SLOT_JOIN_KERNEL_LINK {
				return nil, false
			}
			named[key] = true
		}
	}
	return t, true
}

// add files one record by type after checking its id against its value.
func (t *DriveTopology) add(record *v1.Record) bool {
	id := record.GetId()
	switch value := record.GetValue().(type) {
	case *v1.Record_DiskDetails:
		t.Disks = append(t.Disks, value.DiskDetails)
		return value.DiskDetails.GetName() == id
	case *v1.Record_PhysicalDrive:
		t.Drives = append(t.Drives, value.PhysicalDrive)
		key := value.PhysicalDrive.GetDrive().GetKey()
		return key != "" && id == driveTopologyDrivePrefix+key && len(value.PhysicalDrive.GetPaths()) != 0
	case *v1.Record_Enclosure:
		t.Enclosures = append(t.Enclosures, value.Enclosure)
		return strings.HasPrefix(id, driveTopologyEnclosure)
	case *v1.Record_DriveSlot:
		t.Slots = append(t.Slots, value.DriveSlot)
		return strings.HasPrefix(id, driveTopologySlotPrefix)
	case nil:
		return true // A record type added by a newer broker; this SDK skips it.
	default:
		return false
	}
}
