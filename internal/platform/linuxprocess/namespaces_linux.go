//go:build linux

package linuxprocess

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
)

const (
	idMapBytes = 16 << 10
	// statusScanBytes covers a status file with NGROUPS_MAX (65536) supplementary groups.
	statusScanBytes = 1 << 20
	statusLineBytes = 4096
)

// detailNamespaces reads namespace evidence below the held procfs directory of
// one verified lifetime. The caller rechecks the lifetime after these reads.
func (s *scan) detailNamespaces(target *os.Root, pid uint32) *v1.ProcessNamespaceDetail {
	out := &v1.ProcessNamespaceDetail{}
	pids, err := s.nestedPIDs(target, pid)
	out.NestedPidsStatus = selectedFieldStatus(err)
	if err == nil {
		out.NestedPids = pids
	}
	types := processinventory.NamespaceTypes()
	out.Namespaces = make([]*v1.ProcessNamespace, 0, len(types))
	for _, kind := range types {
		entry := &v1.ProcessNamespace{Type: kind}
		link, linkErr := s.link(target, "ns/"+kind)
		var inode uint64
		if linkErr == nil {
			inode, linkErr = procObjectInode([]byte(link), kind)
		}
		entry.Status = selectedFieldStatus(linkErr)
		if linkErr == nil {
			entry.Inode = &inode
		}
		out.Namespaces = append(out.Namespaces, entry)
	}
	out.UidMap, out.UidMapStatus = s.idMap(target, "uid_map")
	out.GidMap, out.GidMapStatus = s.idMap(target, "gid_map")
	return out
}

func (s *scan) idMap(target *os.Root, name string) ([]*v1.ProcessIDMapRange, v1.Code) {
	data, err := s.read(target, name, idMapBytes)
	var ranges []*v1.ProcessIDMapRange
	if err == nil {
		ranges, err = parseIDMap(data)
	}
	return ranges, selectedFieldStatus(err)
}

// nestedPIDs streams status to its NSpid line. The Groups line before it can be
// hundreds of KiB, so lines are skipped without holding them.
func (s *scan) nestedPIDs(target *os.Root, pid uint32) ([]uint32, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	file, err := target.OpenFile("status", os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	limited := &io.LimitedReader{R: file, N: statusScanBytes + 1}
	reader := bufio.NewReaderSize(limited, statusLineBytes)
	for {
		line, readErr := reader.ReadSlice('\n')
		if bytes.HasPrefix(line, []byte("NSpid:")) {
			if errors.Is(readErr, bufio.ErrBufferFull) {
				return nil, errMalformed
			}
			return parseNestedPIDs(line, pid)
		}
		for errors.Is(readErr, bufio.ErrBufferFull) {
			_, readErr = reader.ReadSlice('\n')
		}
		switch {
		case limited.N == 0:
			return nil, errLimit
		case errors.Is(readErr, io.EOF):
			// Kernels before Linux 4.1 do not report NSpid.
			return nil, fs.ErrNotExist
		case readErr != nil:
			return nil, readErr
		}
		if err = s.ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// parseNestedPIDs returns the status NSpid values. The first value belongs to the
// broker's verified procfs PID namespace and must equal the selected PID.
func parseNestedPIDs(data []byte, pid uint32) ([]uint32, error) {
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		value, ok := bytes.CutPrefix(line, []byte("NSpid:"))
		if !ok {
			continue
		}
		var pids []uint32
		for field := range bytes.FieldsSeq(value) {
			n, err := decimal32(field)
			if err != nil || n == 0 || len(pids) == processinventory.MaxNestedPIDs {
				return nil, errMalformed
			}
			pids = append(pids, n)
		}
		if len(pids) == 0 || pids[0] != pid {
			return nil, errMalformed
		}
		return pids, nil
	}
	// Kernels before Linux 4.1 do not report NSpid.
	return nil, fs.ErrNotExist
}

// parseIDMap reads uid_map or gid_map rows of "inside outside count". An empty
// file is a map that has not been written yet, not an unavailable value.
func parseIDMap(data []byte) ([]*v1.ProcessIDMapRange, error) {
	ranges := make([]*v1.ProcessIDMapRange, 0, bytes.Count(data, []byte{'\n'}))
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var values [3]uint32
		i := 0
		for field := range bytes.FieldsSeq(line) {
			n, err := decimal(field)
			if i == len(values) || err != nil || n > math.MaxUint32 {
				return nil, errMalformed
			}
			values[i] = uint32(n)
			i++
		}
		if i != len(values) || values[2] == 0 || len(ranges) == processinventory.MaxIDMapRanges {
			return nil, errMalformed
		}
		ranges = append(ranges, &v1.ProcessIDMapRange{Inside: values[0], Outside: values[1], Count: values[2]})
	}
	return ranges, nil
}
