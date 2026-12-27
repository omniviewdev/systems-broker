package client_test

import (
	"context"
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func topologyBatch(records ...*v1.Record) *v1.Batch {
	return &v1.Batch{
		Kind:     v1.EventKind_SNAPSHOT_START,
		Metadata: &v1.Metadata{EnumerationComplete: new(true)},
		Records:  records,
	}
}

func validTopologyRecords() []*v1.Record {
	ref := &v1.DriveRef{Key: "wwn:naa.5000c500a1b2c301", Strength: v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_WWN}
	return []*v1.Record{
		{Id: "sdb", Value: &v1.Record_DiskDetails{DiskDetails: &v1.DiskDetails{Name: "sdb", Drive: ref}}},
		{Id: "drive/" + ref.GetKey(), Value: &v1.Record_PhysicalDrive{PhysicalDrive: &v1.PhysicalDrive{
			Drive: ref, Paths: []*v1.DrivePath{{BlockDevice: "sdb"}},
		}}},
		{Id: "enclosure/5003048001c0ffee", Value: &v1.Record_Enclosure{Enclosure: &v1.Enclosure{SlotCount: 1}}},
		{Id: "slot/5003048001c0ffee/n0", Value: &v1.Record_DriveSlot{DriveSlot: &v1.DriveSlot{
			EnclosureId: "enclosure/5003048001c0ffee", DriveKey: new(ref.GetKey()),
			Occupancy: v1.SlotOccupancy_SLOT_OCCUPANCY_OCCUPIED, Join: v1.SlotJoin_SLOT_JOIN_SAS_ADDRESS,
		}}},
	}
}

func TestDriveTopologyProjectsTypedRecords(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if request.GetProbe() != "host.drive-topology" || request.GetLimit() != 0 || len(request.GetFields()) != 0 {
			return errors.New("drive topology must be a bare list")
		}
		return emit(topologyBatch(validTopologyRecords()...))
	})
	topology, err := sdk.DriveTopology(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(topology.Disks) != 1 || len(topology.Drives) != 1 || len(topology.Enclosures) != 1 ||
		len(topology.Slots) != 1 || topology.Partial() {
		t.Fatalf("projection: %+v", topology)
	}
}

// TestDriveTopologyToleratesUnknownRecordTypes: a newer broker may add record
// types that this SDK cannot decode; they are skipped, not fatal.
func TestDriveTopologyToleratesUnknownRecordTypes(t *testing.T) {
	t.Parallel()
	records := append(validTopologyRecords(), &v1.Record{Id: "future/1"})
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		return emit(topologyBatch(records...))
	})
	topology, err := sdk.DriveTopology(ctx)
	if err != nil || len(topology.Slots) != 1 || len(topology.Drives) != 1 {
		t.Fatalf("unknown record type: %v %+v", err, topology)
	}
}

func TestDriveTopologyRejectsInconsistentResults(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func([]*v1.Record) []*v1.Record{
		"duplicate-id":        func(r []*v1.Record) []*v1.Record { return append(r, r[0]) },
		"disk-name":           func(r []*v1.Record) []*v1.Record { r[0].Id = "sdc"; return r },
		"drive-key":           func(r []*v1.Record) []*v1.Record { r[1].Id = "drive/other"; return r },
		"drive-no-paths":      func(r []*v1.Record) []*v1.Record { r[1].GetPhysicalDrive().Paths = nil; return r },
		"slot-orphan":         func(r []*v1.Record) []*v1.Record { return append(r[:2], r[3]) },
		"slot-dangling-drive": func(r []*v1.Record) []*v1.Record { return append(r[:1], r[2:]...) },
		"drive-in-two-slots": func(r []*v1.Record) []*v1.Record {
			return append(r, &v1.Record{Id: "slot/5003048001c0ffee/n1", Value: &v1.Record_DriveSlot{DriveSlot: &v1.DriveSlot{
				EnclosureId: "enclosure/5003048001c0ffee", DriveKey: r[3].GetDriveSlot().DriveKey,
			}}})
		},
		"drive-with-conflicts": func(r []*v1.Record) []*v1.Record {
			r[3].GetDriveSlot().Conflicts = []string{"slot evidence names several drives"}
			return r
		},
		"drive-not-occupied": func(r []*v1.Record) []*v1.Record {
			r[3].GetDriveSlot().Occupancy = v1.SlotOccupancy_SLOT_OCCUPANCY_NO_OS_DEVICE
			return r
		},
		"drive-join-unspecified": func(r []*v1.Record) []*v1.Record {
			r[3].GetDriveSlot().Join = v1.SlotJoin_SLOT_JOIN_UNSPECIFIED
			return r
		},
		"drive-kernel-link-only": func(r []*v1.Record) []*v1.Record {
			r[3].GetDriveSlot().Join = v1.SlotJoin_SLOT_JOIN_KERNEL_LINK
			return r
		},
		"foreign-record": func(r []*v1.Record) []*v1.Record {
			return append(r, &v1.Record{Id: "x", Value: &v1.Record_Disk{Disk: &v1.Disk{Name: "x"}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			records := mutate(validTopologyRecords())
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				return emit(topologyBatch(records...))
			})
			_, err := sdk.DriveTopology(ctx)
			if status, ok := errors.AsType[*client.Error](err); !ok || status.Code != v1.Code_INCOMPATIBLE_VERSION {
				t.Fatalf("accepted inconsistent topology: %v", err)
			}
		})
	}
}

func TestSlotEvidenceSeparatesProofFromAgreement(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		slot *v1.DriveSlot
		want client.SlotEvidence
	}{
		{&v1.DriveSlot{}, client.SlotEvidenceNone},
		{&v1.DriveSlot{DriveKey: new("k"), Join: v1.SlotJoin_SLOT_JOIN_SAS_ADDRESS}, client.SlotEvidenceEnclosure},
		{&v1.DriveSlot{DriveKey: new("k"), Join: v1.SlotJoin_SLOT_JOIN_KERNEL_LINK_AND_FIRMWARE_BAY},
			client.SlotEvidenceTwoReaders},
		{&v1.DriveSlot{DriveKey: new("k"), Join: v1.SlotJoin_SLOT_JOIN_FIRMWARE_BAY}, client.SlotEvidenceOneReader},
		{&v1.DriveSlot{DriveKey: new("k"), Join: v1.SlotJoin_SLOT_JOIN_KERNEL_LINK}, client.SlotEvidenceOneReader},
		{&v1.DriveSlot{Join: v1.SlotJoin_SLOT_JOIN_SAS_ADDRESS}, client.SlotEvidenceNone},
	} {
		if got := client.DriveSlotEvidence(test.slot); got != test.want {
			t.Fatalf("%v: %v, want %v", test.slot, got, test.want)
		}
	}
}

func TestDriveTopologyUnknownProbeIsUnsupported(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		err  *protocol.Error
		want v1.Code
	}{
		{"current broker", &protocol.Error{Code: v1.Code_NOT_FOUND, Message: "reworded",
			Reason: extension.ReasonUnknownProbe}, v1.Code_UNSUPPORTED},
		{"old broker", &protocol.Error{Code: v1.Code_NOT_FOUND, Message: "unknown probe"}, v1.Code_UNSUPPORTED},
		{"other not found", &protocol.Error{Code: v1.Code_NOT_FOUND, Message: "no such record"}, v1.Code_NOT_FOUND},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := pipeClient(
				t,
				func(context.Context, *v1.Request, func(*v1.Batch) error) error { return test.err },
			)
			_, err := sdk.DriveTopology(ctx)
			requireManagementCode(t, err, test.want)
		})
	}
}
