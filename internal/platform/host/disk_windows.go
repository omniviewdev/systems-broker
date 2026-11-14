//go:build windows

package host

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	pdhMoreData             = 0x800007d2
	pdhNoObject             = 0xc0000bb8
	pdhNoCounter            = 0xc0000bb9
	pdhAccessDenied         = 0xc0000bdb
	pdhNewData              = 1
	perfCounterCounter      = 0x10410400
	perfCounterBulkCount    = 0x10410500
	pdhPointerBytes         = 8
	pdhRawItemBytes         = 48
	utf16UnitBytes          = 2
	pdhRawStatusOffset      = 8
	pdhRawFirstValueOffset  = 24
	pdhInfoMinimumBytes     = 8
	maxPDHInstanceChars     = 1024
	maxPDHInstances         = maxRecords + 1 // Include the provider's _Total instance.
	physicalDiskCounterPath = `\PhysicalDisk(*)\`
)

const (
	diskReadBytes = iota
	diskWriteBytes
	diskReads
	diskWrites
	diskCounterCount
)

type pdhProcedures struct {
	open, close, addEnglish, collect, info, array *windows.LazyProc
}

//nolint:gochecknoglobals // Cache fixed, read-only PDH entry points without per-snapshot DLL/procedure allocation.
var diskPDH = newPDHProcedures()

func newPDHProcedures() pdhProcedures {
	dll := windows.NewLazySystemDLL("pdh.dll")
	return pdhProcedures{
		open: dll.NewProc("PdhOpenQueryW"), close: dll.NewProc("PdhCloseQuery"),
		addEnglish: dll.NewProc("PdhAddEnglishCounterW"), collect: dll.NewProc("PdhCollectQueryData"),
		info: dll.NewProc("PdhGetCounterInfoW"), array: dll.NewProc("PdhGetRawCounterArrayW"),
	}
}

func pdhStatus(operation string, result uintptr) error {
	status := uint32(result & math.MaxUint32)
	switch status {
	case 0:
		return nil
	case pdhAccessDenied, uint32(windows.ERROR_ACCESS_DENIED):
		return extension.Status(v1.Code_PERMISSION_DENIED, "%s: native PDH access denied", operation)
	case pdhNoObject, pdhNoCounter:
		return extension.Status(v1.Code_UNSUPPORTED, "%s: native PhysicalDisk provider unavailable", operation)
	default:
		return fmt.Errorf("%s: native PDH status %#x", operation, status)
	}
}

type diskQuery struct {
	handle   uintptr
	counters [diskCounterCount]uintptr
}

func openDiskQuery(ctx context.Context) (*diskQuery, error) {
	if unsafe.Sizeof(uintptr(0)) != pdhPointerBytes {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "native PDH disk layout requires amd64 or arm64")
	}
	for _, procedure := range [...]*windows.LazyProc{
		diskPDH.open, diskPDH.close, diskPDH.addEnglish, diskPDH.collect, diskPDH.info, diskPDH.array,
	} {
		if err := procedure.Find(); err != nil {
			return nil, err
		}
	}
	query := &diskQuery{}
	result, _, _ := diskPDH.open.Call(0, 0, uintptr(unsafe.Pointer(&query.handle)))
	if err := pdhStatus("open disk query", result); err != nil {
		return nil, err
	}
	for at, counter := range [...]string{"Disk Read Bytes/sec", "Disk Write Bytes/sec", "Disk Reads/sec", "Disk Writes/sec"} {
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(err, query.close())
		}
		path, pathErr := windows.UTF16PtrFromString(physicalDiskCounterPath + counter)
		if pathErr != nil {
			return nil, errors.Join(pathErr, query.close())
		}
		// PdhAddEnglishCounter localizes the object/counter names. Keep its
		// wildcard handle for PdhGetRawCounterArray, not formatted sampling.
		status, _, _ := diskPDH.addEnglish.Call(
			query.handle, uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(&query.counters[at])),
		)
		if addErr := pdhStatus("add "+counter, status); addErr != nil {
			return nil, errors.Join(addErr, query.close())
		}
	}
	return query, nil
}

func (q *diskQuery) close() error {
	result, _, _ := diskPDH.close.Call(q.handle)
	return pdhStatus("close disk query", result)
}

func pdhCounterType(counter uintptr) (uint32, error) {
	var size uint32
	result, _, _ := diskPDH.info.Call(counter, 0, uintptr(unsafe.Pointer(&size)), 0)
	if result != pdhMoreData {
		if err := pdhStatus("size disk counter information", result); err != nil {
			return 0, err
		}
	}
	if size < pdhInfoMinimumBytes || size > maxNativeBufferBytes {
		return 0, errors.New("native PDH counter information exceeds buffer bounds")
	}
	buffer := make([]byte, size)
	result, _, _ = diskPDH.info.Call(counter, 0, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&buffer[0])))
	if err := pdhStatus("read disk counter information", result); err != nil {
		return 0, err
	}
	if size < pdhInfoMinimumBytes || uint64(size) > uint64(len(buffer)) {
		return 0, errors.New("truncated native PDH counter information")
	}
	return binary.LittleEndian.Uint32(buffer[4:8]), nil
}

func pdhRawArray(counter uintptr) ([]byte, uint32, error) {
	var size, count uint32
	result, _, _ := diskPDH.array.Call(counter, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), 0)
	if result == 0 && count == 0 {
		return nil, 0, nil
	}
	if result != pdhMoreData {
		if err := pdhStatus("size disk counter array", result); err != nil {
			return nil, 0, err
		}
		return nil, 0, errors.New("native PDH sizing returned entries without a buffer")
	}
	if size == 0 || size > maxNativeBufferBytes || count > maxPDHInstances {
		return nil, 0, errors.New("native PDH disk array exceeds scan bounds")
	}
	buffer := make([]byte, size)
	result, _, _ = diskPDH.array.Call(
		counter, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buffer[0])),
	)
	if err := pdhStatus("read disk counter array", result); err != nil {
		return nil, 0, err
	}
	if uint64(size) > uint64(len(buffer)) || count > maxPDHInstances || uint64(count)*pdhRawItemBytes > uint64(size) {
		return nil, 0, errors.New("truncated native PDH disk array")
	}
	return buffer[:size], count, nil
}

// Decode the documented 64-bit PDH_RAW_COUNTER_ITEM_W ABI. All native name
// pointers must refer to terminated UTF-16 strings inside the returned buffer.
func decodePDHValue(buffer []byte, at uint32, kind uint32) (string, uint64, error) {
	start := uint64(at) * pdhRawItemBytes
	if start+pdhRawItemBytes > uint64(len(buffer)) {
		return "", 0, errors.New("truncated native PDH disk item")
	}
	item := buffer[start : start+pdhRawItemBytes]
	name, nameErr := pdhBufferString(buffer, binary.LittleEndian.Uint64(item[:pdhPointerBytes]))
	if nameErr != nil {
		return "", 0, nameErr
	}
	if name == "_Total" {
		return name, 0, nil
	}
	status := binary.LittleEndian.Uint32(item[pdhRawStatusOffset:])
	if status != 0 && status != pdhNewData {
		return "", 0, fmt.Errorf("invalid native PDH disk item status %#x", status)
	}
	value := binary.LittleEndian.Uint64(item[pdhRawFirstValueOffset:])
	switch kind {
	case perfCounterCounter:
		if value > math.MaxUint32 {
			return "", 0, errors.New("overflowing native PDH operation count")
		}
	case perfCounterBulkCount:
		if value > math.MaxInt64 {
			return "", 0, errors.New("negative native PDH byte count")
		}
	default:
		return "", 0, errors.New("native PDH disk counter type is not cumulative")
	}
	return name, value, nil
}

func pdhBufferString(buffer []byte, address uint64) (string, error) {
	if len(buffer) == 0 {
		return "", errors.New("empty native PDH name buffer")
	}
	base := uint64(uintptr(unsafe.Pointer(&buffer[0])))
	if address < base || address-base >= uint64(len(buffer)) || (address-base)%utf16UnitBytes != 0 {
		return "", errors.New("native PDH name points outside its buffer")
	}
	offset := address - base
	count := min((uint64(len(buffer))-offset)/utf16UnitBytes, uint64(maxPDHInstanceChars+1))
	units := unsafe.Slice((*uint16)(unsafe.Pointer(&buffer[offset])), count)
	for at, unit := range units {
		if unit == 0 {
			return windows.UTF16ToString(units[:at]), nil
		}
	}
	return "", errors.New("unterminated or oversized native PDH instance name")
}

type diskCounters struct {
	values  [diskCounterCount]uint64
	present uint8
	invalid bool
}

func physicalDiskID(instance string) (string, bool, error) {
	if instance == "_Total" {
		return "", false, nil
	}
	number, _, _ := strings.Cut(instance, " ")
	id, err := strconv.ParseUint(number, 10, 32)
	if err != nil {
		return "", false, errors.New("unrecognized native PhysicalDisk instance")
	}
	return "PhysicalDrive" + strconv.FormatUint(id, 10), true, nil
}

func addPDHValues(ctx context.Context, disks map[string]*diskCounters, field int, kind uint32,
	buffer []byte, count uint32, metadata *v1.Metadata,
) error {
	for at := range count {
		if err := ctx.Err(); err != nil {
			return err
		}
		instance, value, decodeErr := decodePDHValue(buffer, at, kind)
		if decodeErr != nil {
			enumerationGap(metadata, decodeErr.Error())
			continue
		}
		id, include, idErr := physicalDiskID(instance)
		if idErr != nil {
			enumerationGap(metadata, idErr.Error())
			continue
		}
		if !include {
			continue
		}
		counters := disks[id]
		if counters == nil {
			if len(disks) == maxRecords {
				enumerationGap(metadata, "disk scan reached 65536-record cap")
				continue
			}
			counters = &diskCounters{}
			disks[id] = counters
		}
		bit := uint8(1) << field
		if counters.present&bit != 0 {
			counters.invalid = true
			enumerationGap(metadata, "duplicate native PhysicalDisk identity")
		}
		counters.values[field] = value
		counters.present |= bit
	}
	return nil
}

func collectDisks(ctx context.Context, b *v1.Batch) error {
	query, openErr := openDiskQuery(ctx)
	if openErr != nil {
		return openErr
	}
	defer func() {
		if closeErr := query.close(); closeErr != nil {
			limitation(b.GetMetadata(), closeErr.Error())
		}
	}()
	status, _, _ := diskPDH.collect.Call(query.handle)
	if err := pdhStatus("collect disk query", status); err != nil {
		return err
	}
	disks := make(map[string]*diskCounters)
	for field, counter := range query.counters {
		if err := ctx.Err(); err != nil {
			return err
		}
		kind, typeErr := pdhCounterType(counter)
		if typeErr != nil {
			return typeErr
		}
		want := uint32(perfCounterCounter)
		if field == diskReadBytes || field == diskWriteBytes {
			want = perfCounterBulkCount
		}
		if kind != want {
			return extension.Status(v1.Code_UNSUPPORTED, "native PhysicalDisk counter type %#x is not cumulative", kind)
		}
		buffer, count, arrayErr := pdhRawArray(counter)
		if arrayErr != nil {
			return arrayErr
		}
		if err := addPDHValues(ctx, disks, field, kind, buffer, count, b.GetMetadata()); err != nil {
			return err
		}
	}
	appendPDHDisks(b, disks)
	limitation(
		b.GetMetadata(),
		"Windows PDH disk io_time_ms unavailable; native operation counts are 32-bit and may wrap",
	)
	sortRecords(b)
	return nil
}

func appendPDHDisks(b *v1.Batch, disks map[string]*diskCounters) {
	const allCounters = (1 << diskCounterCount) - 1
	for name, counters := range disks {
		if counters.invalid || counters.present != allCounters {
			enumerationGap(b.GetMetadata(), "incomplete native PhysicalDisk counter set: "+name)
			continue
		}
		disk := &v1.Disk{
			Name:      name,
			ReadBytes: counters.values[diskReadBytes], WriteBytes: counters.values[diskWriteBytes],
			Reads: counters.values[diskReads], Writes: counters.values[diskWrites],
		}
		b.Records = append(b.GetRecords(), &v1.Record{Id: name, Value: &v1.Record_Disk{Disk: disk}})
	}
}
