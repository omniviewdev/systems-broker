// Package linuxzfs reads the OpenZFS cache and the state of imported pools from the
// kernel statistics that the zfs module keeps in memory. It runs no zpool or zfs
// command and opens no /dev/zfs ioctl; pool configuration belongs to the Proxmox API.
package linuxzfs

import (
	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Probe is the ZFS probe ID.
const Probe = "host.zfs"

// Record ID of the cache and prefix of the pool records.
const (
	ArcRecordID      = "zfs-arc"
	PoolRecordPrefix = "zfs-pool/"
)

func descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:      Probe,
		Version: "1",
		Description: "OpenZFS adaptive replacement cache sizes, targets and hit counters, and the state of " +
			"each imported pool",
		Domain:     "host",
		Platforms:  []string{"linux"},
		Operations: []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:       "poll",
		Facilities: []string{"/proc/spl/kstat/zfs/arcstats", "/proc/spl/kstat/zfs/<pool>/state",
			"/proc/spl/kstat/zfs/<pool>/guid", "/sys/module/zfs"},
		Privileges: []string{"none; the kstat files are world-readable"},
		Cost: "one arcstats read of about 8 KiB and two small reads per pool; the state read takes no " +
			"pool lock and the kernel computes it from memory",
		Sensitivity:    "pool names",
		DefaultEnabled: true,
		Fallback:       "none; without the zfs module the probe reports the facility as absent",
		OperationCapabilities: []*v1.OperationCapabilityDeclaration{{
			Id: "zfs.cache", Operation: v1.Operation_LIST,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_HOST,
		}, {
			Id: "zfs.pools", Operation: v1.Operation_LIST,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_HOST,
		}},
	}
}
