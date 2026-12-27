// Package linuxsensors reads temperature, fan, voltage, power and current channels from
// Linux hwmon. Each chip is read by its own worker with its own time bound, so one slow
// or stuck chip cannot delay the others, and a chip whose earlier read has not returned
// is not read again. Drive temperatures from drivetemp are never read, because the read
// sends an ATA SMART command that spins up a sleeping disk.
package linuxsensors

import (
	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Probe is the sensors probe ID.
const Probe = "host.sensors"

// RecordPrefix starts every sensor record ID.
const RecordPrefix = "sensor/"

func descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:          Probe,
		Version:     "1",
		Description: "Linux hwmon temperature, fan, voltage, power and current channels with limits, alarms and faults",
		Domain:      "host",
		Platforms:   []string{"linux"},
		Operations:  []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:        "poll",
		Facilities:  []string{"/sys/class/hwmon"},
		Privileges:  []string{"none for most drivers; a value a driver restricts is reported as denied"},
		Cost: "one small sysfs read per attribute. Many drivers answer from a cache; others start an " +
			"SMBus, LPC or ACPI transaction, and nvme sends an admin command (a SMART log or feature read) " +
			"per value. Only CPU-register chips (coretemp, k10temp) are read on every poll; every other chip " +
			"is read at most once per 30 s for the whole broker and served from that read in between. " +
			"Each read has a 1 s bound",
		Sensitivity:    "hardware inventory: chip names, bus addresses and labels",
		DefaultEnabled: true,
		Fallback: "none; drivetemp values are not read so that a sleeping disk stays asleep, and a chip " +
			"that does not answer is reported as timed out or busy with its last known channels",
		OperationCapabilities: []*v1.OperationCapabilityDeclaration{{
			Id: "host.sensors", Operation: v1.Operation_LIST,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_HOST,
		}},
	}
}
