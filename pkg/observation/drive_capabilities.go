package observation

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// DriveTopologyCapabilities declares drive topology and enclosure status
// evidence without collecting. Policy denial and unsupported platforms stay
// distinct from an empty result.
func DriveTopologyCapabilities(ctx context.Context, broker *client.Client) []OperationCapability {
	entries, _ := declareCapabilities(ctx, broker, devicedetails.DriveTopologyProbe,
		CapabilityDriveTopology, CapabilityEnclosureStatus)
	return entries
}

// DriveTopologyOutcome derives operation evidence from one DriveTopology call.
// Enclosure status is degraded when any processor was not read completely,
// so sysfs-only slots are not mistaken for SES-backed slots. Without the
// enclosure query grant, or for processors refused as a known risk, it is
// denied by policy.
func DriveTopologyOutcome(topology *client.DriveTopology, err error) []OperationCapability {
	if err != nil {
		return []OperationCapability{
			capabilityOutcome(CapabilityDriveTopology, false, err),
			capabilityOutcome(CapabilityEnclosureStatus, false, err),
		}
	}
	var processors, complete, denied, policy int
	for _, enclosure := range topology.Enclosures {
		for _, processor := range enclosure.GetProcessors() {
			processors++
			read := processor.GetRead()
			if read == v1.EnclosureRead_ENCLOSURE_READ_COMPLETE {
				complete++
			}
			if read == v1.EnclosureRead_ENCLOSURE_READ_PERMISSION_DENIED {
				denied++
			}
			if read == v1.EnclosureRead_ENCLOSURE_READ_NOT_GRANTED ||
				read == v1.EnclosureRead_ENCLOSURE_READ_REFUSED_KNOWN_RISK {
				policy++
			}
		}
	}
	enclosure := capability(CapabilityEnclosureStatus, CapabilityAvailable, CapabilityNone)
	switch {
	case complete == processors:
	case complete != 0:
		enclosure = capability(CapabilityEnclosureStatus, CapabilityDegraded, CapabilityPartial)
	case policy == processors:
		enclosure = capability(CapabilityEnclosureStatus, CapabilityUnavailable, CapabilityPolicyDenied)
	case denied == processors:
		enclosure = capability(CapabilityEnclosureStatus, CapabilityUnavailable, CapabilityPermissionDenied)
	default:
		enclosure = capability(CapabilityEnclosureStatus, CapabilityUnavailable, CapabilityFailed)
	}
	return []OperationCapability{capabilityOutcome(CapabilityDriveTopology, topology.Partial(), nil), enclosure}
}
