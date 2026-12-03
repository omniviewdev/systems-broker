// Package processinventory defines the broker's one-shot process inventory contract.
package processinventory

import (
	"math"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	Probe = "process-inventory"
	Source = "darwin.libproc"
	MaxRows = 128
	MaxResponseBytes = 128 << 10
	maxIdentityBytes = 256
)

func ValidRef(ref *v1.ProcessRef) bool {
	return ref.GetPid() != 0 && ref.GetPid() <= math.MaxInt32 && ref.GetStartToken() != 0 &&
		validIdentity(ref.GetHostId()) && validIdentity(ref.GetBootId()) && validIdentity(ref.GetNamespace()) &&
		len(ref.ProtoReflect().GetUnknown()) == 0
}

func validIdentity(s string) bool {
	return s != "" && len(s) <= maxIdentityBytes && utf8.ValidString(s)
}

func ValidSection(section v1.ProcessInventorySection) bool {
	return section == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES ||
		section == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS ||
		section == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS
}

func MatchesSection(result *v1.ProcessInventory, section v1.ProcessInventorySection) bool {
	if result.GetSection() != section {
		return false
	}
	files, connections, threads := len(result.GetFiles()), len(result.GetConnections()), len(result.GetThreads())
	switch section {
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES:
		return files <= MaxRows && connections == 0 && threads == 0
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS:
		return files == 0 && connections <= MaxRows && threads == 0
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS:
		return files == 0 && connections == 0 && threads <= MaxRows
	default:
		return false
	}
}
