//go:build windows

//nolint:testpackage // Fixtures decode native PDH buffers and assert consumer-visible disk and completeness semantics.
package host

import (
	"encoding/binary"
	"math"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func pdhDiskFixture(t *testing.T, instance string, value uint64) []byte {
	t.Helper()
	name, err := windows.UTF16FromString(instance)
	if err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, pdhRawItemBytes+len(name)*utf16UnitBytes)
	var pin runtime.Pinner
	pin.Pin(&buffer[0])
	t.Cleanup(pin.Unpin)
	address := uint64(uintptr(unsafe.Pointer(&buffer[pdhRawItemBytes])))
	binary.LittleEndian.PutUint64(buffer[:pdhPointerBytes], address)
	binary.LittleEndian.PutUint64(buffer[pdhRawFirstValueOffset:], value)
	// The second raw value is a timestamp, never the cumulative counter.
	binary.LittleEndian.PutUint64(buffer[pdhRawFirstValueOffset+pdhPointerBytes:], 999999)
	for at, unit := range name {
		binary.LittleEndian.PutUint16(buffer[pdhRawItemBytes+at*utf16UnitBytes:], unit)
	}
	return buffer
}

func TestPDHDisksExposeCumulativeRawValues(t *testing.T) {
	t.Parallel()
	metadata := &v1.Metadata{EnumerationComplete: new(true)}
	disks := make(map[string]*diskCounters)
	for field, value := range [diskCounterCount]uint64{1234567, 7654321, 123, 456} {
		kind := uint32(perfCounterCounter)
		if field == diskReadBytes || field == diskWriteBytes {
			kind = perfCounterBulkCount
		}
		buffer := pdhDiskFixture(t, "17 C: D:", value)
		if err := addPDHValues(t.Context(), disks, field, kind, buffer, 1, metadata); err != nil {
			t.Fatal(err)
		}
	}
	batch := &v1.Batch{Metadata: metadata}
	appendPDHDisks(batch, disks)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetId() != "PhysicalDrive17" {
		t.Fatalf("native disk identity lost: %v", batch)
	}
	disk := batch.GetRecords()[0].GetDisk()
	if disk.GetReadBytes() != 1234567 || disk.GetWriteBytes() != 7654321 ||
		disk.GetReads() != 123 || disk.GetWrites() != 456 || disk.GetIoTimeMs() != 0 {
		t.Fatalf("native raw cumulative counters changed units: %v", disk)
	}
	if !metadata.GetEnumerationComplete() {
		t.Fatal("complete native counter set reported incomplete")
	}
}

func TestPDHDisksNeverInventMissingCounters(t *testing.T) {
	t.Parallel()
	batch := &v1.Batch{Metadata: &v1.Metadata{EnumerationComplete: new(true)}}
	disks := map[string]*diskCounters{"PhysicalDrive0": {present: 1, values: [diskCounterCount]uint64{123}}}
	appendPDHDisks(batch, disks)
	if len(batch.GetRecords()) != 0 || !batch.GetMetadata().GetPartial() ||
		batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("missing native counters became measured zeros: %v", batch)
	}
}

func TestPDHRawValuesRejectInvalidStatusNamesAndOverflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		value  uint64
		kind   uint32
		mutate func([]byte)
	}{
		{name: "operation overflow", value: math.MaxUint32 + 1, kind: perfCounterCounter},
		{name: "negative signed value", value: math.MaxUint64, kind: perfCounterBulkCount},
		{
			name: "bad status", kind: perfCounterBulkCount,
			mutate: func(buffer []byte) { binary.LittleEndian.PutUint32(buffer[pdhRawStatusOffset:], pdhNoCounter) },
		},
		{
			name: "foreign name pointer", kind: perfCounterBulkCount,
			mutate: func(buffer []byte) { binary.LittleEndian.PutUint64(buffer[:pdhPointerBytes], math.MaxUint64) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			buffer := pdhDiskFixture(t, "0 C:", tc.value)
			if tc.mutate != nil {
				tc.mutate(buffer)
			}
			if _, _, err := decodePDHValue(buffer, 0, tc.kind); err == nil {
				t.Fatal("invalid native disk counter accepted")
			}
		})
	}
}

func TestPDHDiskIdentityIgnoresDriveLetterChangesAndAggregate(t *testing.T) {
	t.Parallel()
	for _, instance := range []string{"7 C:", "7 D: E:", "7"} {
		id, include, err := physicalDiskID(instance)
		if err != nil || !include || id != "PhysicalDrive7" {
			t.Fatalf("%q changed disk identity: %q %t %v", instance, id, include, err)
		}
	}
	if _, include, err := physicalDiskID("_Total"); err != nil || include {
		t.Fatalf("aggregate counted as physical disk: %t %v", include, err)
	}
}
