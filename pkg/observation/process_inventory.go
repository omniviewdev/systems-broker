package observation

import (
	"context"
	"math"
	"strconv"
	"time"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	maxInventoryReply = 800 << 10 // 128 KiB protobuf, worst-case JSON escaping and row overhead.
	maxInventoryRows  = 128
	maxInventoryPath  = 4096
	maxInventoryLabel = 64
	maxThreadName     = 256
)

type processInventoryRequest struct {
	processSelectionRequest

	Section string `json:"section"`
}

type processInventoryReply struct {
	processInventoryRequest

	State      string                  `json:"state"`
	Sample     *processInventorySample `json:"sample,omitempty"`
	Capability *OperationCapability    `json:"capability,omitempty"`
}

type processInventorySample struct {
	SampledAtMS int64  `json:"sampledAtMs"`
	Partial     bool   `json:"partial"`
	Truncated   bool   `json:"truncated"`
	Skipped     uint32 `json:"skipped"`
	Rows        any    `json:"rows"`
}

type processFileRow struct {
	FD         uint32  `json:"fd"`
	Kind       string  `json:"kind"`
	Path       *string `json:"path"`
	Flags      *uint32 `json:"flags"`
	Offset     *int64  `json:"offset"`
	AccessMode *string `json:"accessMode"`
}

type processConnectionRow struct {
	FD            uint32  `json:"fd"`
	Family        string  `json:"family"`
	Protocol      string  `json:"protocol"`
	LocalAddress  *string `json:"localAddress"`
	LocalPort     *uint32 `json:"localPort"`
	RemoteAddress *string `json:"remoteAddress"`
	RemotePort    *uint32 `json:"remotePort"`
	State         *string `json:"state"`
}

type processThreadRow struct {
	ThreadID        string  `json:"threadId"`
	Name            *string `json:"name"`
	State           *string `json:"state"`
	CPUUserNS       *uint64 `json:"cpuUserNs"`
	CPUSystemNS     *uint64 `json:"cpuSystemNs"`
	CurrentPriority *int32  `json:"currentPriority"`
	BasePriority    *int32  `json:"basePriority"`
}

type processInventoryClient interface {
	ProcessInventory(context.Context, *v1.ProcessRef, v1.ProcessInventorySection) (*v1.Batch, error)
}

func inventorySection(section string) v1.ProcessInventorySection {
	switch section {
	case "files":
		return v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES
	case "connections":
		return v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS
	case "threads":
		return v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS
	default:
		return v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED
	}
}

func selectedOperation(section v1.ProcessInventorySection) CapabilityID {
	switch section {
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES:
		return CapabilityProcessFiles
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS:
		return CapabilityProcessConnections
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS:
		return CapabilityProcessThreads
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED:
	}
	return CapabilityProcessOverview
}

func projectProcessInventory(
	batch *v1.Batch, from *hostSource, key lifetime, section v1.ProcessInventorySection,
) *processInventorySample {
	inventory := batch.GetProcessInventory()
	observed := selectedObservationTime(batch, inventory.GetRef(), from, key)
	if observed == 0 || inventory.GetSection() != section {
		return nil
	}
	if len(inventory.GetFiles())+len(inventory.GetConnections())+len(inventory.GetThreads()) > maxInventoryRows {
		return nil
	}
	out := &processInventorySample{
		SampledAtMS: observed / int64(time.Millisecond),
		Partial: batch.GetMetadata().
			GetPartial(),
		Truncated: inventory.GetTruncated(),
		Skipped:   inventory.GetSkipped(),
	}
	var ok bool
	switch section {
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES:
		ok = out.projectFiles(inventory)
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS:
		ok = out.projectConnections(inventory)
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS:
		ok = out.projectThreads(inventory)
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED:
	}
	if !ok {
		return nil
	}
	return out
}

// projectFiles fills out with the file rows of a files-only inventory, or reports a malformed one.
func (out *processInventorySample) projectFiles(inventory *v1.ProcessInventory) bool {
	if len(inventory.GetConnections()) != 0 || len(inventory.GetThreads()) != 0 {
		return false
	}
	files := inventory.GetFiles()
	rows := make([]processFileRow, 0, len(files))
	for _, f := range files {
		row, partial, ok := projectFileRow(f)
		if !ok {
			return false
		}
		out.Partial = out.Partial || partial
		rows = append(rows, row)
	}
	out.Rows = rows
	return true
}

// projectFileRow reports whether the file is well formed, and whether a field of it was dropped.
func projectFileRow(f *v1.ProcessFile) (processFileRow, bool, bool) {
	if f == nil || f.GetFd() > math.MaxInt32 || !validInventoryText(f.GetKind(), maxInventoryLabel) {
		return processFileRow{}, false, false
	}
	path := inventoryText(f.Path, maxInventoryPath)
	offset := f.Offset
	if offset != nil && (*offset < -int64(maxSafeInt) || *offset > int64(maxSafeInt)) {
		offset = nil
	}
	partial := f.Path != nil && path == nil || f.Offset != nil && offset == nil
	return processFileRow{FD: f.GetFd(), Kind: f.GetKind(), Path: path, Flags: f.Flags,
		Offset: offset, AccessMode: processFileAccessMode(f.GetAccessMode())}, partial, true
}

// projectConnections fills out with the rows of a connections-only inventory, or reports a malformed one.
func (out *processInventorySample) projectConnections(inventory *v1.ProcessInventory) bool {
	if len(inventory.GetFiles()) != 0 || len(inventory.GetThreads()) != 0 {
		return false
	}
	connections := inventory.GetConnections()
	rows := make([]processConnectionRow, 0, len(connections))
	for _, c := range connections {
		row, partial, ok := projectConnectionRow(c)
		if !ok {
			return false
		}
		out.Partial = out.Partial || partial
		rows = append(rows, row)
	}
	out.Rows = rows
	return true
}

// projectConnectionRow reports whether the connection is well formed, and whether a field of it was dropped.
func projectConnectionRow(c *v1.ProcessConnection) (processConnectionRow, bool, bool) {
	if c == nil || c.GetFd() > math.MaxInt32 || !validInventoryText(c.GetFamily(), maxInventoryLabel) ||
		!validInventoryText(c.GetProtocol(), maxInventoryLabel) ||
		c.GetLocalPort() > math.MaxUint16 || c.GetRemotePort() > math.MaxUint16 {
		return processConnectionRow{}, false, false
	}
	local, remote := inventoryText(c.LocalAddress, maxInventoryPath), inventoryText(c.RemoteAddress, maxInventoryPath)
	state := inventoryText(c.State, maxInventoryLabel)
	partial := c.LocalAddress != nil && local == nil || c.RemoteAddress != nil && remote == nil ||
		c.State != nil && state == nil
	return processConnectionRow{
		FD:            c.GetFd(),
		Family:        c.GetFamily(),
		Protocol:      c.GetProtocol(),
		LocalAddress:  local,
		LocalPort:     c.LocalPort,
		RemoteAddress: remote,
		RemotePort:    c.RemotePort,
		State:         state,
	}, partial, true
}

// projectThreads fills out with the rows of a threads-only inventory, or reports a malformed one.
func (out *processInventorySample) projectThreads(inventory *v1.ProcessInventory) bool {
	if len(inventory.GetFiles()) != 0 || len(inventory.GetConnections()) != 0 {
		return false
	}
	threads := inventory.GetThreads()
	rows := make([]processThreadRow, 0, len(threads))
	for _, t := range threads {
		row, partial, ok := projectThreadRow(t)
		if !ok {
			return false
		}
		out.Partial = out.Partial || partial
		rows = append(rows, row)
	}
	out.Rows = rows
	return true
}

// projectThreadRow reports whether the thread is well formed, and whether a field of it was dropped.
func projectThreadRow(t *v1.ProcessThread) (processThreadRow, bool, bool) {
	if t == nil || t.GetThreadId() == 0 {
		return processThreadRow{}, false, false
	}
	name, state := inventoryText(t.Name, maxThreadName), inventoryText(t.State, maxInventoryLabel)
	user := safeCounter(optional(t.CpuUserNs != nil, t.GetCpuUserNs()))
	system := safeCounter(optional(t.CpuSystemNs != nil, t.GetCpuSystemNs()))
	partial := t.Name != nil && name == nil || t.State != nil && state == nil ||
		t.CpuUserNs != nil && user == nil || t.CpuSystemNs != nil && system == nil
	return processThreadRow{
		ThreadID:        strconv.FormatUint(t.GetThreadId(), 10),
		Name:            name,
		State:           state,
		CPUUserNS:       user,
		CPUSystemNS:     system,
		CurrentPriority: t.CurrentPriority,
		BasePriority:    t.BasePriority,
	}, partial, true
}

func validInventoryText(s string, maxBytes int) bool {
	return s != "" && len(s) <= maxBytes && utf8.ValidString(s) && text(s, maxBytes) == s
}

func inventoryText(s *string, maxBytes int) *string {
	if s != nil && validInventoryText(*s, maxBytes) {
		return s
	}
	return nil
}

func processFileAccessMode(mode v1.ProcessFileAccessMode) *string {
	switch mode {
	case v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_ONLY:
		return new("read-only")
	case v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_WRITE_ONLY:
		return new("write-only")
	case v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_WRITE:
		return new("read-write")
	case v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_UNSPECIFIED:
	}
	return nil
}
