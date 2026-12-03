package observation

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestIORecheckSupersedesDetailsWithoutChangingBaseEvidence(t *testing.T) {
	var calls atomic.Int32
	c := capabilityTestConnection(t, func(_ context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
		if q.GetCapabilityDeclaration() {
			return testCapabilityDeclaration(q, v1.CapabilityStatus_CAP_NOT_ASSESSED, emit)
		}
		switch q.GetProbe() {
		case diskIOProbe:
			if !q.GetRequireFresh() {
				return extension.Status(v1.Code_INVALID_ARGUMENT, "recheck did not request a fresh cut")
			}
			b := testIOBatch(Disk, time.Duration(calls.Add(1))*time.Second, testDisk("disk0", 1024, 1024))
			b.Metadata.Partial, b.SyncState = false, v1.SyncState_SYNCHRONIZED
			return emit(b)
		case devicedetails.DiskProbe:
			mount := "/before"
			if calls.Load() > 1 {
				mount = "/after"
			}
			b := detailFixtureBatch(diskDetailFixture(&v1.DiskDetails{Name: "disk0", Volumes: []*v1.DiskVolume{{Mount: mount}}}))
			b.Metadata.Source = devicedetails.DiskProbe
			return emit(b)
		default:
			return extension.Status(v1.Code_INVALID_ARGUMENT, "unrequested probe")
		}
	})
	s := New(t.Context(), c, Options{DeviceDetails: true})
	initial := readCapabilityTestSnapshot(t, s, Disk, false)
	if calls.Load() != 0 || len(initial.Entries) != 2 || initial.Entries[1].Availability != CapabilityUnknown {
		t.Fatalf("initial declaration performed a native IO read: %+v", initial)
	}
	before := readCapabilityTestSnapshot(t, s, Disk, true)
	after := readCapabilityTestSnapshot(t, s, Disk, true)
	if before.Epoch != after.Epoch || before.Entries[0] != after.Entries[0] ||
		before.Entries[1].Availability != CapabilityAvailable || after.Entries[1].Availability != CapabilityAvailable ||
		after.Entries[1].Revision <= before.Entries[1].Revision {
		t.Fatalf("replacing readable mount data did not supersede just the metadata revision: %+v → %+v", before, after)
	}
}
