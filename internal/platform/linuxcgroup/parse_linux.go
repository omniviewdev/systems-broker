//go:build linux

package linuxcgroup

import (
	"bytes"
	"errors"
	"strconv"
)

// memoryStat holds the reported memory.stat keys.
type memoryStat struct {
	anon, file, kernel, kernelStack, pagetables, sock, shmem Counter
	fileMapped, fileDirty, fileWriteback, swapcached         Counter
	slabReclaimable, slabUnreclaimable, pgfault, pgmajfault  Counter
	workingsetRefaultAnon, workingsetRefaultFile             Counter
}

func (s *memoryStat) counter(key []byte) *Counter {
	switch string(key) {
	case "anon":
		return &s.anon
	case "file":
		return &s.file
	case "kernel":
		return &s.kernel
	case "kernel_stack":
		return &s.kernelStack
	case "pagetables":
		return &s.pagetables
	case "sock":
		return &s.sock
	case "shmem":
		return &s.shmem
	case "file_mapped":
		return &s.fileMapped
	case "file_dirty":
		return &s.fileDirty
	case "file_writeback":
		return &s.fileWriteback
	case "swapcached":
		return &s.swapcached
	case "slab_reclaimable":
		return &s.slabReclaimable
	case "slab_unreclaimable":
		return &s.slabUnreclaimable
	case "pgfault":
		return &s.pgfault
	case "pgmajfault":
		return &s.pgmajfault
	case "workingset_refault_anon":
		return &s.workingsetRefaultAnon
	case "workingset_refault_file":
		return &s.workingsetRefaultFile
	default:
		return nil
	}
}

// groupEvents holds cgroup.events.
type groupEvents struct{ populated, frozen Counter }

func (e *groupEvents) counter(key []byte) *Counter {
	switch string(key) {
	case "populated":
		return &e.populated
	case "frozen":
		return &e.frozen
	default:
		return nil
	}
}

// pidsEvents holds the pids.events key every kernel prints.
type pidsEvents struct{ max Counter }

func (e *pidsEvents) counter(key []byte) *Counter {
	if string(key) == "max" {
		return &e.max
	}
	return nil
}

// trimValue removes the single trailing newline of a one-value kernel file.
func trimValue(raw []byte) string {
	return string(bytes.TrimSuffix(raw, []byte{'\n'}))
}

// parseGroupEvents requires populated; frozen is absent before Linux 5.2.
func parseGroupEvents(raw []byte) (groupEvents, error) {
	var events groupEvents
	err := parseKeyed(raw, &events)
	if err != nil || !events.populated.Present || events.populated.Value > 1 || events.frozen.Value > 1 {
		return groupEvents{}, ErrMalformed
	}
	return events, nil
}

// ioDevice holds one io.stat row.
type ioDevice struct {
	major, minor                             uint32
	rbytes, wbytes, rios, wios, dbytes, dios Counter
}

func (d *ioDevice) counter(key []byte) *Counter {
	switch string(key) {
	case "rbytes":
		return &d.rbytes
	case "wbytes":
		return &d.wbytes
	case "rios":
		return &d.rios
	case "wios":
		return &d.wios
	case "dbytes":
		return &d.dbytes
	case "dios":
		return &d.dios
	default:
		return nil
	}
}

var errIOLimit = errors.New("io.stat device bound exceeded")

// parseIOStat reads "MAJ:MIN key=value ..." rows. Unknown keys, such as io.cost or
// io.latency statistics, are ignored. The kernel prints a row without counters for
// a device on which the group has no accounted reads or writes; such a row is no
// value and is omitted. Any malformed row rejects the whole file: keeping the
// valid rows would understate the group's accounted I/O.
func parseIOStat(raw []byte, out []ioDevice) ([]ioDevice, error) {
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		row, err := parseIORow(line)
		if err != nil {
			return out, err
		}
		if !row.counted() {
			continue
		}
		if len(out) == maxIODevices {
			return out, errIOLimit
		}
		for i := range out {
			if out[i].major == row.major && out[i].minor == row.minor {
				return out, ErrMalformed
			}
		}
		out = append(out, row)
	}
	return out, nil
}

func parseIORow(line []byte) (ioDevice, error) {
	device, rest, _ := bytes.Cut(line, []byte{' '})
	var row ioDevice
	var err error
	if row.major, row.minor, err = parseDeviceNumber(device); err != nil {
		return ioDevice{}, err
	}
	for field := range bytes.FieldsSeq(rest) {
		key, value, found := bytes.Cut(field, []byte{'='})
		if !found || setCounter(row.counter(key), value) != nil {
			return ioDevice{}, ErrMalformed
		}
	}
	return row, nil
}

func (d *ioDevice) counted() bool {
	return d.rbytes.Present || d.wbytes.Present || d.rios.Present || d.wios.Present || d.dbytes.Present ||
		d.dios.Present
}

// parseDeviceNumber parses a "MAJ:MIN" device field of mountinfo or io.stat.
func parseDeviceNumber(field []byte) (uint32, uint32, error) {
	major, minor, ok := bytes.Cut(field, []byte{':'})
	a, errA := strconv.ParseUint(string(major), 10, 32)
	b, errB := strconv.ParseUint(string(minor), 10, 32)
	if !ok || errA != nil || errB != nil {
		return 0, 0, ErrMalformed
	}
	return uint32(a), uint32(b), nil
}
