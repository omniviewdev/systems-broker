//go:build linux

package linuxprocess

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"slices"
	"strconv"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxcgroup"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
)

var errProcPIDNamespace = errors.New("procfs PID values do not belong to the broker PID namespace")

func (s *scan) verifyProcPID(proc *os.Root) error {
	pid := os.Getpid()
	if pid <= 0 || pid > math.MaxInt32 {
		return errProcPIDNamespace
	}
	return s.verifyNamespacePID(proc, "self/status", uint32(pid))
}

func (s *scan) verifyNamespacePID(proc *os.Root, status string, expected uint32) error {
	data, err := s.read(proc, status, maxFileBytes)
	if err != nil {
		return err
	}
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		value, ok := bytes.CutPrefix(line, []byte("NSpid:"))
		if !ok {
			continue
		}
		// The first PID is relative to this procfs mount. More than one
		// means the mount belongs to an ancestor PID namespace.
		pid, parseErr := decimal32(bytes.TrimSpace(value))
		if parseErr == nil && pid == expected {
			return nil
		}
		break
	}
	return errProcPIDNamespace
}

type processTable struct {
	records  []*v1.Record
	samples  map[string]cpuHistory
	entries  int
	pids     int
	complete bool
}

func (s *scan) metadata(proc *os.Root, identity *facts) bool {
	data, err := s.read(proc, "stat", maxGlobalBytes)
	if err == nil {
		identity.bootNS, err = parseBootTime(data)
	}
	if err != nil {
		s.issue(err)
	}
	data, err = s.read(proc, "self/mountinfo", maxGlobalBytes)
	if err == nil {
		err = parseProcVisibility(data)
	}
	if err != nil {
		s.issue(err)
	}
	return err == nil
}

func (s *scan) table(proc *os.Root, identity facts, fields fieldSet, pid uint32, visible bool) (processTable, error) {
	table := processTable{complete: visible}
	if fields.cpu {
		table.samples = make(map[string]cpuHistory)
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
		table.complete = false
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
		if !errors.Is(err, fs.ErrNotExist) {
			table.complete = false
			s.issue(err)
		}
		return
	}
	defer root.Close()
	record, sample, err := s.processAt(root, proc, identity, pid, fields)
	if errors.Is(err, errNotSelected) {
		return
	}
	if err != nil {
		table.complete = false
		s.issue(err)
		return
	}
	table.complete = true
	if fields.cpu {
		table.samples[record.GetId()] = s.cpu(record, sample)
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
		if s.scanNames(proc, identity, fields, names, table) {
			table.complete = false
			return nil
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			table.complete = false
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
		if errors.Is(err, errNotSelected) {
			continue
		}
		if err != nil {
			table.complete = false
			s.issue(err)
			continue
		}
		if fields.cpu {
			table.samples[record.GetId()] = s.cpu(record, sample)
		}
		table.records = append(table.records, record)
	}
	return s.remaining <= 0
}

// cpu sets the record's CPU rate against the newest kept sample of its
// lifetime that is minCPUInterval to maxCPUInterval older, and returns the
// samples to keep. A sample closer than minCPUInterval to the latest is not
// kept, so a later read still has a long enough interval; otherwise it
// becomes the latest and the latest the earlier one.
func (s *scan) cpu(record *v1.Record, sample cpuSample) cpuHistory {
	history, ok := s.p.previous[record.GetId()]
	if !ok {
		s.cpuBaseline++
		return cpuHistory{latest: sample}
	}
	if sample.user < history.latest.user || sample.system < history.latest.system {
		s.cpuBaseline++
		s.changed++
		return cpuHistory{latest: sample}
	}
	base, found := history.latest, false
	for _, candidate := range []struct {
		sample cpuSample
		kept   bool
	}{{history.latest, true}, {history.earlier, history.hasEarlier}} {
		if elapsed := sample.when.Sub(
			candidate.sample.when,
		); candidate.kept && elapsed >= minCPUInterval && elapsed <= maxCPUInterval &&
			sample.user >= candidate.sample.user &&
			sample.system >= candidate.sample.system {
			base, found = candidate.sample, true
			break
		}
	}
	if found {
		delta := float64(sample.user-base.user) + float64(sample.system-base.system)
		cores := delta / float64(sample.when.Sub(base.when))
		record.GetProcess().CpuCores = &cores
	} else {
		s.cpuBaseline++
	}
	switch elapsed := sample.when.Sub(history.latest.when); {
	case elapsed < 0 || elapsed > maxCPUInterval:
		return cpuHistory{latest: sample}
	case elapsed < minCPUInterval:
		return history
	default:
		return cpuHistory{latest: sample, earlier: history.latest, hasEarlier: true}
	}
}

// ConfirmAbsent checks only previously observed rows missing from an incomplete
// snapshot. Candidate uncertainty leaves that row retained and reports one bounded
// error alongside any independently authoritative absence proofs.
func (p *probe) ConfirmAbsent(ctx context.Context, request *v1.Request, candidates []*v1.Record) ([]string, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	pid, subtree, err := requestedSelection(request)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, contextError(ctx)
	}
	root, proc, err := p.openRoots()
	if err != nil {
		return nil, nativeError(ctx, err, "open procfs for membership confirmation")
	}
	defer root.Close()
	defer proc.Close()
	s := newScan(ctx, p)
	identity, err := s.facts(root, proc)
	if err != nil {
		return nil, nativeError(ctx, err, "verify membership host, boot and PID namespace identity")
	}
	data, visibilityErr := s.read(proc, "self/mountinfo", maxGlobalBytes)
	if visibilityErr == nil {
		visibilityErr = parseProcVisibility(data)
	}
	var absent []string
	unresolved := false
	for i, candidate := range candidates {
		if ctx.Err() != nil {
			return nil, contextError(ctx)
		}
		if i >= maxProcesses || s.remaining <= 0 {
			unresolved = true
			break
		}
		if s.candidateAbsent(proc, identity, pid, subtree, candidate, visibilityErr == nil) {
			absent = append(absent, candidate.GetId())
		} else {
			unresolved = true
		}
	}
	if ctx.Err() != nil {
		return nil, contextError(ctx)
	}
	if unresolved {
		return absent, errors.New("some process memberships remain unverified")
	}
	return absent, nil
}

func (s *scan) candidateAbsent(
	proc *os.Root,
	identity facts,
	pid uint32,
	subtree string,
	candidate *v1.Record,
	visible bool,
) bool {
	reference := candidate.GetProcess().GetRef()
	if reference == nil || reference.GetPid() == 0 ||
		candidate.GetId() != resourceid.Process(reference) {
		return false
	}
	if pid != 0 && reference.GetPid() != pid {
		return true
	}
	if reference.GetHostId() != identity.host || reference.GetBootId() != identity.boot ||
		reference.GetNamespace() != identity.namespace {
		return true
	}
	root, err := proc.OpenRoot(strconv.FormatUint(uint64(reference.GetPid()), 10))
	if err != nil {
		// hidepid can make a live PID indistinguishable from an absent one.
		return visible && errors.Is(err, fs.ErrNotExist)
	}
	defer root.Close()
	current, err := s.stat(root)
	// A different verified start token proves the old lifetime ended. A
	// matching token or failed stat never proves exit.
	if err != nil || current.pid != reference.GetPid() {
		return false
	}
	if current.start != reference.GetStartToken() {
		return true
	}
	return subtree != "" && s.leftSubtree(root, &current, subtree)
}

// leftSubtree proves that a live process moved out of the selected subtree:
// its membership is read between two stat reads of the same lifetime.
func (s *scan) leftSubtree(root *os.Root, current *processStat, subtree string) bool {
	cgroup, err := s.cgroup(root)
	if err != nil {
		return false
	}
	last, err := s.stat(root)
	return err == nil && last.pid == current.pid && last.start == current.start &&
		!linuxcgroup.InSubtree(cgroup, subtree)
}
