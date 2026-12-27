// Package processinventory defines the broker's one-shot process observation contracts.
package processinventory

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	Probe            = "process-inventory"
	darwinSource     = "darwin.libproc"
	linuxSource      = "linux/procfs"
	MaxRows          = 128
	MaxResponseBytes = 128 << 10
	maxIdentityBytes = 256
)

// SourceForNamespace binds a selected observation's native facility to the
// namespace format that issued its process reference.
func SourceForNamespace(namespace string) string {
	if namespace == "host" {
		return darwinSource
	}
	inode, ok := strings.CutPrefix(namespace, "pid:[")
	if !ok {
		return ""
	}
	inode, ok = strings.CutSuffix(inode, "]")
	if !ok {
		return ""
	}
	if n, err := strconv.ParseUint(inode, 10, 64); err == nil && n != 0 {
		return linuxSource
	}
	return ""
}

func IsLinuxNamespace(namespace string) bool {
	return SourceForNamespace(namespace) == linuxSource
}

// ValidRef requires complete lifetime evidence. A Linux start tick of zero
// denotes a real process created during the first scheduler tick.
func ValidRef(ref *v1.ProcessRef) bool {
	return ref.GetPid() != 0 && ref.GetPid() <= math.MaxInt32 &&
		(ref.GetStartToken() != 0 || IsLinuxNamespace(ref.GetNamespace())) &&
		validIdentity(ref.GetHostId()) && validIdentity(ref.GetBootId()) && validIdentity(ref.GetNamespace()) &&
		len(ref.ProtoReflect().GetUnknown()) == 0
}

// DetailPartial means at least one native metric group could not be read.
func DetailPartial(detail *v1.ProcessDetail) bool {
	return detail.GetExecutableStatus() != v1.Code_OK || detail.GetVirtualStatus() != v1.Code_OK ||
		detail.GetRusageStatus() != v1.Code_OK || detail.GetCpuStatus() != v1.Code_OK ||
		detail.SmapsStatus != nil && detail.GetSmapsStatus() != v1.Code_OK ||
		cgroupPartial(detail.GetCgroup())
}

func cgroupPartial(group *v1.ProcessCgroupDetail) bool {
	return group != nil && (group.GetMemoryCurrentStatus() != v1.Code_OK ||
		group.GetMemoryMaxStatus() != v1.Code_OK || group.GetCpuStatus() != v1.Code_OK)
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
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED:
	}
	return false
}
