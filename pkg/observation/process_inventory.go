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
	files, connections, threads := inventory.GetFiles(), inventory.GetConnections(), inventory.GetThreads()
	if len(files)+len(connections)+len(threads) > maxInventoryRows {
		return nil
	}
	out := &processInventorySample{
		SampledAtMS: observed / int64(time.Millisecond),
		Partial: batch.GetMetadata().
			GetPartial(),
		Truncated: inventory.GetTruncated(),
		Skipped:   inventory.GetSkipped(),
	}
	switch section {
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES:
		if len(connections) != 0 || len(threads) != 0 {
			return nil
		}
		rows := make([]processFileRow, 0, len(files))
		for _, f := range files {
			if f == nil || f.GetFd() > math.MaxInt32 || !validInventoryText(f.GetKind(), maxInventoryLabel) {
				return nil
			}
			path := inventoryText(f.Path, maxInventoryPath)
			offset := f.Offset
			if offset != nil && (*offset < -int64(maxSafeInt) || *offset > int64(maxSafeInt)) {
				offset = nil
			}
			out.Partial = out.Partial || f.Path != nil && path == nil || f.Offset != nil && offset == nil
			rows = append(rows, processFileRow{FD: f.GetFd(), Kind: f.GetKind(), Path: path, Flags: f.Flags,
				Offset: offset, AccessMode: processFileAccessMode(f.GetAccessMode())})
		}
		out.Rows = rows
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS:
		if len(files) != 0 || len(threads) != 0 {
			return nil
		}
		rows := make([]processConnectionRow, 0, len(connections))
		for _, c := range connections {
			if c == nil || c.GetFd() > math.MaxInt32 || !validInventoryText(c.GetFamily(), maxInventoryLabel) ||
				!validInventoryText(
					c.GetProtocol(),
					maxInventoryLabel,
				) || c.GetLocalPort() > math.MaxUint16 || c.GetRemotePort() > math.MaxUint16 {
				return nil
			}
			local, remote := inventoryText(
				c.LocalAddress,
				maxInventoryPath,
			), inventoryText(
				c.RemoteAddress,
				maxInventoryPath,
			)
			state := inventoryText(c.State, maxInventoryLabel)
			out.Partial = out.Partial || c.LocalAddress != nil && local == nil ||
				c.RemoteAddress != nil && remote == nil ||
				c.State != nil && state == nil
			rows = append(rows, processConnectionRow{
				FD:            c.GetFd(),
				Family:        c.GetFamily(),
				Protocol:      c.GetProtocol(),
				LocalAddress:  local,
				LocalPort:     c.LocalPort,
				RemoteAddress: remote,
				RemotePort:    c.RemotePort,
				State:         state,
			})
		}
		out.Rows = rows
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS:
		if len(files) != 0 || len(connections) != 0 {
			return nil
		}
		rows := make([]processThreadRow, 0, len(threads))
		for _, t := range threads {
			if t == nil || t.GetThreadId() == 0 {
				return nil
			}
			name, state := inventoryText(t.Name, maxThreadName), inventoryText(t.State, maxInventoryLabel)
			user := safeCounter(optional(t.CpuUserNs != nil, t.GetCpuUserNs()))
			system := safeCounter(optional(t.CpuSystemNs != nil, t.GetCpuSystemNs()))
			out.Partial = out.Partial || t.Name != nil && name == nil || t.State != nil && state == nil ||
				t.CpuUserNs != nil && user == nil || t.CpuSystemNs != nil && system == nil
			rows = append(
				rows,
				processThreadRow{
					ThreadID:        strconv.FormatUint(t.GetThreadId(), 10),
					Name:            name,
					State:           state,
					CPUUserNS:       user,
					CPUSystemNS:     system,
					CurrentPriority: t.CurrentPriority,
					BasePriority:    t.BasePriority,
				},
			)
		}
		out.Rows = rows
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED:
		return nil
	default:
		return nil
	}
	return out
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
