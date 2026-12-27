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
	// MaxNestedPIDs is Linux's 32 nested PID namespaces plus the initial one.
	MaxNestedPIDs = 33
	// MaxIDMapRanges is Linux's limit on uid_map and gid_map rows.
	MaxIDMapRanges = 340
	// MaxTunInterfaceBytes is Linux IFNAMSIZ without its terminating NUL.
	MaxTunInterfaceBytes = 15
	// MaxAnonInodeTypeBytes bounds an anonymous inode class name.
	MaxAnonInodeTypeBytes = 64
)

// NamespaceTypes lists the Linux namespace types a process detail inspects, in order.
func NamespaceTypes() [8]string {
	return [8]string{"cgroup", "ipc", "mnt", "net", "pid", "time", "user", "uts"}
}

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
		cgroupPartial(detail.GetCgroup()) || namespacesPartial(detail.GetNamespaces())
}

// namespacesPartial ignores UNSUPPORTED: a kernel without a namespace type or
// NSpid has nothing more to read. Denied and failed reads are partial.
func namespacesPartial(detail *v1.ProcessNamespaceDetail) bool {
	if detail == nil {
		return false
	}
	incomplete := func(code v1.Code) bool { return code != v1.Code_OK && code != v1.Code_UNSUPPORTED }
	if incomplete(detail.GetNestedPidsStatus()) || incomplete(detail.GetUidMapStatus()) ||
		incomplete(detail.GetGidMapStatus()) {
		return true
	}
	for _, namespace := range detail.GetNamespaces() {
		if incomplete(namespace.GetStatus()) {
			return true
		}
	}
	return false
}

// ValidNamespaceDetail verifies a Linux namespace detail's shape: one entry per
// inspected type in order, values present exactly when OK, and native bounds.
func ValidNamespaceDetail(detail *v1.ProcessNamespaceDetail, pid uint32) bool {
	if len(detail.ProtoReflect().GetUnknown()) != 0 ||
		!selectedPresence(detail.GetNestedPidsStatus(), len(detail.GetNestedPids()) != 0) ||
		len(detail.GetNestedPids()) > MaxNestedPIDs ||
		len(detail.GetNestedPids()) != 0 && detail.GetNestedPids()[0] != pid ||
		!validIDMap(detail.GetUidMapStatus(), detail.GetUidMap()) ||
		!validIDMap(detail.GetGidMapStatus(), detail.GetGidMap()) {
		return false
	}
	types := NamespaceTypes()
	if len(detail.GetNamespaces()) != len(types) {
		return false
	}
	for i, namespace := range detail.GetNamespaces() {
		if namespace.GetType() != types[i] || !selectedPresence(namespace.GetStatus(), namespace.Inode != nil) ||
			namespace.Inode != nil && namespace.GetInode() == 0 {
			return false
		}
	}
	return true
}

// validIDMap permits an empty OK map: the user namespace map is not written yet.
func validIDMap(code v1.Code, ranges []*v1.ProcessIDMapRange) bool {
	if code != v1.Code_OK {
		return selectedPresence(code, false) && len(ranges) == 0
	}
	if len(ranges) > MaxIDMapRanges {
		return false
	}
	for _, r := range ranges {
		if r.GetCount() == 0 || len(r.ProtoReflect().GetUnknown()) != 0 {
			return false
		}
	}
	return true
}

// selectedPresence accepts the selected-read status codes and requires a value
// exactly when the code is OK.
func selectedPresence(code v1.Code, present bool) bool {
	if code == v1.Code_OK {
		return present
	}
	return !present && (code == v1.Code_PERMISSION_DENIED || code == v1.Code_UNSUPPORTED || code == v1.Code_INTERNAL)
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
