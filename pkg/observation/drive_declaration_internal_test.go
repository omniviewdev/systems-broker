package observation

import (
	"context"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
)

// TestEnclosureStatusIsPolicyDeniedWithoutTheGrant (V8): a broker granted
// drive topology but not enclosure queries declares no enclosure.status
// operation, which reads as denied by policy before any collection.
func TestEnclosureStatusIsPolicyDeniedWithoutTheGrant(t *testing.T) {
	t.Parallel()
	for _, granted := range []bool{false, true} {
		descriptor := devicedetails.DriveTopology(nil, granted).Descriptor()
		c := capabilityTestConnection(t, func(_ context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
			return emit(&v1.Batch{InstanceId: ioTestInstance, Kind: v1.EventKind_SNAPSHOT_START,
				Records: []*v1.Record{{Id: q.GetId(), Value: &v1.Record_Capability{Capability: &v1.Capability{
					Descriptor_: descriptor, Status: v1.CapabilityStatus_AVAILABLE,
				}}}}})
		})
		entries := DriveTopologyCapabilities(t.Context(), c)
		enclosure := entries[len(entries)-1]
		denied := enclosure.ID == CapabilityEnclosureStatus && enclosure.Availability == CapabilityUnavailable &&
			enclosure.Reason == CapabilityPolicyDenied
		if denied == granted {
			t.Fatalf("granted=%v: enclosure status %+v", granted, enclosure)
		}
	}
}
