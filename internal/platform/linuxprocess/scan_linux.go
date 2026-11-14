//go:build linux

package linuxprocess

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type processTable struct {
	records  []*v1.Record
	samples  map[string]cpuSample
	entries  int
	pids     int
	complete bool
}

func (s *scan) metadata(proc *os.Root, identity *facts) {
	data, err := s.read(proc, "stat", maxGlobalBytes)
	if err == nil {
		identity.bootNS, err = parseBootTime(data)
	}
	if err != nil {
		s.issue(err)
	}
	data, err = s.read(proc, "self/mountinfo", maxGlobalBytes)
	if err != nil {
		s.issue(err)
		return
	}
	// Entirely hidden processes cannot be counted. Report detectable restrictions.
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		left, right, ok := bytes.Cut(line, []byte(" - proc "))
		if !ok || (!bytes.Contains(left, []byte(" /proc ")) && !bytes.Contains(left, []byte(" / "))) {
			continue
		}
		if bytes.Contains(right, []byte("hidepid=")) && !bytes.Contains(right, []byte("hidepid=0")) {
			s.denied++
		}
		if bytes.Contains(right, []byte("subset=pid")) {
			s.denied++
		}
	}
}

func (s *scan) table(proc *os.Root, identity facts, fields fieldSet, pid uint32) (processTable, error) {
	var table processTable
	if fields.cpu {
		table.samples = make(map[string]cpuSample)
	}
	if pid != 0 {
		s.selectedProcess(proc, identity, fields, pid, &table)
	} else if err := s.scanDirectory(proc, identity, fields, &table); err != nil {
		return table, err
	}
	if s.ctx.Err() != nil {
		return table, contextError(s.ctx)
	}
	if s.remaining <= 0 && s.limited == 0 {
		s.limited++
	}
	slices.SortFunc(table.records, func(a, b *v1.Record) int {
		return cmp.Compare(a.GetProcess().GetRef().GetPid(), b.GetProcess().GetRef().GetPid())
	})
	return table, nil
}

func (s *scan) selectedProcess(proc *os.Root, identity facts, fields fieldSet, pid uint32, table *processTable) {
	root, err := proc.OpenRoot(strconv.FormatUint(uint64(pid), 10))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// A restricted or unverified proc mount may hide a live PID.
			table.complete = s.denied == 0 && s.gone == 0 && s.malformed == 0 &&
				s.failed == 0 && s.limited == 0
		} else {
			s.issue(err)
		}
		return
	}
	defer root.Close()
	record, sample, err := s.processAt(root, proc, identity, pid, fields)
	if err != nil {
		s.issue(err)
		return
	}
	table.complete = true
	if fields.cpu {
		s.cpu(record, sample)
		table.samples[record.GetId()] = sample
	}
	table.records = append(table.records, record)
}

func (s *scan) scanDirectory(proc *os.Root, identity facts, fields fieldSet, table *processTable) error {
	directory, err := proc.Open(".")
	if err != nil {
		return nativeError(s.ctx, err, "enumerate procfs")
	}
	defer directory.Close()
	for {
		if s.ctx.Err() != nil {
			return contextError(s.ctx)
		}
		names, readErr := directory.Readdirnames(directoryBatchSize)
		if s.scanNames(proc, identity, fields, names, table) || errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			s.issue(readErr)
			return nil
		}
	}
}

func (s *scan) scanNames(proc *os.Root, identity facts, fields fieldSet, names []string, table *processTable) bool {
	for _, name := range names {
		if s.ctx.Err() != nil {
			return true
		}
		table.entries++
		if table.entries > maxDirectoryEntries || s.remaining <= 0 {
			s.limited++
			return true
		}
		pid, err := decimal32([]byte(name))
		if err != nil || pid == 0 || name[0] == '0' {
			continue
		}
		table.pids++
		if table.pids > maxProcesses {
			s.limited++
			return true
		}
		record, sample, err := s.process(proc, identity, pid, fields)
		if err != nil {
			s.issue(err)
			continue
		}
		if fields.cpu {
			s.cpu(record, sample)
			table.samples[record.GetId()] = sample
		}
		table.records = append(table.records, record)
	}
	return s.remaining <= 0
}

func (s *scan) cpu(record *v1.Record, sample cpuSample) {
	previous, ok := s.p.previous[record.GetId()]
	if !ok || !sample.when.After(previous.when) {
		s.cpuBaseline++
		return
	}
	if sample.user < previous.user || sample.system < previous.system {
		s.cpuBaseline++
		s.changed++
		return
	}
	delta := float64(sample.user-previous.user) + float64(sample.system-previous.system)
	cores := delta / float64(sample.when.Sub(previous.when).Nanoseconds())
	record.GetProcess().CpuCores = &cores
}
