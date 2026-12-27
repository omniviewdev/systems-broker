//go:build windows

//nolint:testpackage // Private Windows ABI layouts and process, UTF-16, socket, and time parsers need direct native fixtures.
package portable

import (
	"encoding/binary"
	"math"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/omniviewdev/systems-broker/internal/resourceid"
)

func TestWindowsPublicNeighborABILayout(t *testing.T) {
	t.Parallel()
	const (
		neighborRowBytes    = 88
		neighborTableOffset = 8
	)
	if got := unsafe.Sizeof(windowsNeighborRow{}); got != neighborRowBytes {
		t.Fatalf("MIB_IPNET_ROW2 size: got %d, want %d", got, neighborRowBytes)
	}
	if got := unsafe.Offsetof(windowsNeighborTable{}.rows); got != neighborTableOffset {
		t.Fatalf("MIB_IPNET_TABLE2 rows offset: got %d, want %d", got, neighborTableOffset)
	}
}

func TestWindowsProcessMappingPreservesCreationResolution(t *testing.T) {
	t.Parallel()
	const (
		processPID         = 42
		parentPID          = 7
		creationToken      = 133444736001234567
		creationUnixNano   = 1700000000123456700
		userTicks          = 1234
		systemTicks        = 5678
		nanosecondsPerTick = 100
		threadCount        = 9
		residentBytes      = 4096
		virtualBytes       = 8192
		readBytes          = 10
		writeBytes         = 11
	)
	identity := nativeIdentity{host: "machine-guid", boot: "boot-guid", namespace: "windows:silo:0"}
	info := windows.SYSTEM_PROCESS_INFORMATION{
		UniqueProcessID: processPID, InheritedFromUniqueProcessID: parentPID,
		CreateTime: creationToken, UserTime: userTicks, KernelTime: systemTicks,
		NumberOfThreads: threadCount, WorkingSetSize: residentBytes, VirtualSize: virtualBytes,
		ReadTransferCount: readBytes, WriteTransferCount: writeBytes,
	}
	entry, err := mapWindowsProcess(identity, &info, "native.exe")
	if err != nil {
		t.Fatal(err)
	}
	if entry.GetRef().GetStartToken() != uint64(info.CreateTime) ||
		entry.GetRef().GetPid() != processPID || entry.GetParentPid() != parentPID {
		t.Fatalf("incorrect native identity mapping: %v", entry)
	}
	if entry.GetStartUnixNano() != creationUnixNano || entry.GetCpuUserNs() != userTicks*nanosecondsPerTick ||
		entry.GetCpuSystemNs() != systemTicks*nanosecondsPerTick {
		t.Fatalf("native time resolution lost: %v", entry)
	}
	if entry.GetUserId() != "" || entry.GetGroupId() != "" {
		t.Fatal("numeric UID/GID invented for Windows snapshot")
	}
	if entry.GetRssBytes() != residentBytes || entry.GetVirtualBytes() != virtualBytes ||
		entry.GetThreads() != threadCount || entry.GetReadBytes() != readBytes || entry.GetWriteBytes() != writeBytes {
		t.Fatalf("incorrect native metric mapping: %v", entry)
	}
	info.CreateTime++
	other, err := mapWindowsProcess(identity, &info, "native.exe")
	if err != nil || resourceid.Process(other.GetRef()) == resourceid.Process(entry.GetRef()) {
		t.Fatal("100ns native creation resolution was truncated")
	}
	info.CreateTime = 0
	if _, invalidErr := mapWindowsProcess(identity, &info, "native.exe"); invalidErr == nil {
		t.Fatal("process without creation identity accepted")
	}
}

func TestWindowsProcessMetricAvailabilityAndOwnership(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		userTime   int64
		systemTime int64
		want       map[string]string
	}{
		{
			name: "measured zero",
			want: map[string]string{
				"cpuUserNs": `"0"`, "cpuSystemNs": `"0"`, "rssBytes": `"0"`,
				"virtualBytes": `"0"`, "threads": "0",
			},
		},
		{
			name: "negative user counter", userTime: -1,
			want: map[string]string{
				"cpuSystemNs": `"0"`, "rssBytes": `"0"`, "virtualBytes": `"0"`, "threads": "0",
			},
		},
		{
			name: "overflowing system counter", systemTime: math.MaxInt64,
			want: map[string]string{
				"cpuUserNs": `"0"`, "rssBytes": `"0"`, "virtualBytes": `"0"`, "threads": "0",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			identity := nativeIdentity{host: "machine-guid", boot: "boot-guid", namespace: "windows:silo:0"}
			info := windows.SYSTEM_PROCESS_INFORMATION{
				UniqueProcessID: 42, CreateTime: 133444736001234567,
				UserTime: test.userTime, KernelTime: test.systemTime,
			}
			entry, err := mapWindowsProcess(identity, &info, "native.exe")
			if err != nil {
				t.Fatal(err)
			}
			info.WorkingSetSize = 1
			other, err := mapWindowsProcess(identity, &info, "other.exe")
			if err != nil {
				t.Fatal(err)
			}
			*other.RssBytes = 2
			assertNativeProcessMetricJSON(t, entry, test.want)
		})
	}
}

func TestWindowsNativeUTF16StringStaysWithinBuffer(t *testing.T) {
	t.Parallel()
	const (
		bufferBytes       = 32
		stringOffset      = 16
		codeUnitBytes     = 2
		validStringBytes  = 4
		oddStringBytes    = 3
		excessStringBytes = 20
	)
	buffer := make([]byte, bufferBytes)
	binary.LittleEndian.PutUint16(buffer[stringOffset:], 'o')
	binary.LittleEndian.PutUint16(buffer[stringOffset+codeUnitBytes:], 'k')
	value := windows.NTUnicodeString{
		Length: validStringBytes, MaximumLength: validStringBytes,
		Buffer: (*uint16)(unsafe.Pointer(&buffer[stringOffset])),
	}
	got, err := windowsNativeString(buffer, value)
	if err != nil || got != "ok" {
		t.Fatalf("native string: %q, %v", got, err)
	}
	value.Length = oddStringBytes
	if _, oddLengthErr := windowsNativeString(buffer, value); oddLengthErr == nil {
		t.Fatal("odd UTF-16 byte count accepted")
	}
	value.Length, value.MaximumLength = excessStringBytes, excessStringBytes
	if _, boundsErr := windowsNativeString(buffer, value); boundsErr == nil {
		t.Fatal("out-of-buffer native string accepted")
	}
}

func TestWindowsTCP4TableMapping(t *testing.T) {
	t.Parallel()
	const (
		countBytes       = 4
		rowBytes         = 24
		establishedState = 5
		localPort        = 443
		remotePort       = 55000
		ownerPID         = 123
		localIPOffset    = 4
		localPortOffset  = 8
		remoteIPOffset   = 12
		remotePortOffset = 16
		ownerPIDOffset   = 20
		excessRowCount   = 2
	)
	buffer := make([]byte, countBytes+rowBytes)
	binary.LittleEndian.PutUint32(buffer, 1)
	row := buffer[countBytes:]
	binary.LittleEndian.PutUint32(row, establishedState)
	copy(row[localIPOffset:], []byte{127, 0, 0, 1})
	binary.BigEndian.PutUint16(row[localPortOffset:], localPort)
	copy(row[remoteIPOffset:], []byte{10, 1, 2, 3})
	binary.BigEndian.PutUint16(row[remotePortOffset:], remotePort)
	binary.LittleEndian.PutUint32(row[ownerPIDOffset:], ownerPID)
	rows, err := parseWindowsSocketTable(t.Context(), buffer, windows.AF_INET, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("native TCP row count: got %d, want 1", len(rows))
	}
	entry := rows[0].socket
	if rows[0].pid != ownerPID || entry.GetLocalAddress() != "127.0.0.1" || entry.GetLocalPort() != localPort ||
		entry.GetRemoteAddress() != "10.1.2.3" || entry.GetRemotePort() != remotePort ||
		entry.GetState() != "ESTABLISHED" {
		t.Fatalf("incorrect native TCP row: %v", rows[0])
	}
	if entry.GetOwnershipComplete() || len(entry.GetOwners()) != 0 {
		t.Fatal("unvalidated PID became a complete native owner")
	}
	binary.LittleEndian.PutUint32(buffer, excessRowCount)
	if _, boundsErr := parseWindowsSocketTable(t.Context(), buffer, windows.AF_INET, true); boundsErr == nil {
		t.Fatal("native row count exceeded buffer without error")
	}
}

func TestWindowsUDP6ScopeMapping(t *testing.T) {
	t.Parallel()
	const (
		countBytes      = 4
		rowBytes        = 28
		interfaceIndex  = 9
		localPort       = 53
		ownerPID        = 99
		scopeOffset     = 16
		localPortOffset = 20
		ownerPIDOffset  = 24
	)
	buffer := make([]byte, countBytes+rowBytes)
	binary.LittleEndian.PutUint32(buffer, 1)
	row := buffer[countBytes:]
	copy(row, []byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1})
	binary.LittleEndian.PutUint32(row[scopeOffset:], interfaceIndex)
	binary.BigEndian.PutUint16(row[localPortOffset:], localPort)
	binary.LittleEndian.PutUint32(row[ownerPIDOffset:], ownerPID)
	rows, err := parseWindowsSocketTable(t.Context(), buffer, windows.AF_INET6, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("native UDP6 row count: got %d, want 1", len(rows))
	}
	entry := rows[0].socket
	if rows[0].pid != ownerPID || entry.GetLocalAddress() != "fe80::1%9" ||
		entry.GetLocalPort() != localPort || entry.GetState() != "" {
		t.Fatalf("incorrect native UDP6 row: %v", rows[0])
	}
}

func TestWindowsNativeTimeConversionBounds(t *testing.T) {
	t.Parallel()
	if _, negativeConverted := windows100ns(-1); negativeConverted {
		t.Fatal("negative native CPU counter accepted")
	}
	if _, overflowConverted := windows100ns(math.MaxInt64); overflowConverted {
		t.Fatal("overflowing native CPU counter accepted")
	}
	if _, epochConverted := windowsStartUnixNano(0); epochConverted {
		t.Fatal("pre-epoch native creation timestamp accepted")
	}
}
