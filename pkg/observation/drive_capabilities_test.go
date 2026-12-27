package observation_test

import (
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/observation"
)

// TestDriveTopologyOutcomeSeparatesPolicyFromFailure: a passive broker or a
// processor refused as a known risk is a policy decision, not a failure.
func TestDriveTopologyOutcomeSeparatesPolicyFromFailure(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		read v1.EnclosureRead
		want observation.CapabilityReason
	}{
		{v1.EnclosureRead_ENCLOSURE_READ_NOT_GRANTED, observation.CapabilityPolicyDenied},
		{v1.EnclosureRead_ENCLOSURE_READ_REFUSED_KNOWN_RISK, observation.CapabilityPolicyDenied},
		{v1.EnclosureRead_ENCLOSURE_READ_PERMISSION_DENIED, observation.CapabilityPermissionDenied},
		{v1.EnclosureRead_ENCLOSURE_READ_DEFERRED, observation.CapabilityFailed},
		{v1.EnclosureRead_ENCLOSURE_READ_COMPLETE, observation.CapabilityNone},
	} {
		topology := &client.DriveTopology{
			Batch:      &v1.Batch{Metadata: &v1.Metadata{EnumerationComplete: new(true)}},
			Enclosures: []*v1.Enclosure{{Processors: []*v1.EnclosureProcessor{{Read: test.read}}}},
		}
		got := observation.DriveTopologyOutcome(topology, nil)[1]
		if got.ID != observation.CapabilityEnclosureStatus || got.Reason != test.want {
			t.Fatalf("%v: %+v, want %v", test.read, got, test.want)
		}
	}
}
