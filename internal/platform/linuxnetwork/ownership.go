package linuxnetwork

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	maxIssueDetails       = 31
	maxProcStatBytes      = 16 << 10
	maxIdentityFileBytes  = 256
	procDirectoryPageSize = 128
	procStartFieldIndex   = 19
)

type issueSet struct {
	values []string
}

func (s *issueSet) add(value string) {
	if slices.Contains(s.values, value) {
		return
	}
	if len(s.values) < maxIssueDetails {
		s.values = append(s.values, value)
	} else if len(s.values) == maxIssueDetails {
		s.values = append(s.values, "additional distinct collection limitations were omitted")
	}
}

func (s *issueSet) merge(other issueSet) {
	for _, value := range other.values {
		s.add(value)
	}
}

type ownershipLimits struct {
	processes  int
	tasks      int
	fds        int
	references int
}

type ownershipResult struct {
	owners   map[uint64][]*v1.ProcessRef
	complete bool
	issues   issueSet
}

func readSmallFile(path string, maxBytes int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, int64(maxBytes)+1))
	if closeErr := file.Close(); closeErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	if readErr != nil {
		return nil, readErr
	}
	if len(data) > maxBytes {
		return nil, errors.New("native procfs field exceeded its size bound")
	}
	return data, nil
}

func parseStartToken(data []byte, pid uint32) (uint64, error) {
	if len(data) > maxProcStatBytes {
		return 0, errMalformed
	}
	// comm may contain spaces, closing parentheses and newlines. Only the final
	// ')' precedes the fixed numeric/state suffix of proc_pid_stat(5).
	text := string(data)
	open := strings.IndexByte(text, '(')
	end := strings.LastIndexByte(text, ')')
	if open < 2 || end <= open || end+2 >= len(data) || data[end+1] != ' ' {
		return 0, errMalformed
	}
	parsedPID, err := strconv.ParseUint(strings.TrimSpace(text[:open]), 10, 32)
	if err != nil || uint32(parsedPID) != pid {
		return 0, errMalformed
	}
	field := 0
	for value := range strings.FieldsSeq(text[end+2:]) {
		if field == 0 && len(value) != 1 {
			return 0, errMalformed
		}
		if field == procStartFieldIndex {
			start, parseErr := strconv.ParseUint(value, 10, 64)
			if parseErr != nil {
				return 0, errMalformed
			}
			return start, nil
		}
		field++
	}
	return 0, errMalformed
}

func parseSocketLink(value string) (uint64, bool) {
	if !strings.HasPrefix(value, "socket:[") || !strings.HasSuffix(value, "]") {
		return 0, false
	}
	value = value[8 : len(value)-1]
	if value == "" {
		return 0, false
	}
	for _, c := range value {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	inode, err := strconv.ParseUint(value, 10, 64)
	return inode, err == nil && inode != 0
}

func validNamespace(value, kind string) bool {
	prefix := kind + ":["
	if !strings.HasPrefix(value, prefix) || !strings.HasSuffix(value, "]") {
		return false
	}
	value = value[len(prefix) : len(value)-1]
	if value == "" {
		return false
	}
	for _, c := range value {
		if c < '0' || c > '9' {
			return false
		}
	}
	n, err := strconv.ParseUint(value, 10, 64)
	return err == nil && n != 0
}

func readProcessToken(dir string, pid uint32) (uint64, string, error) {
	data, err := readSmallFile(filepath.Join(dir, "stat"), maxProcStatBytes)
	if err != nil {
		return 0, "", err
	}
	start, err := parseStartToken(data, pid)
	if err != nil {
		return 0, "", err
	}
	namespace, err := os.Readlink(filepath.Join(dir, "ns", "pid"))
	if err != nil {
		return 0, "", err
	}
	if !validNamespace(namespace, "pid") {
		return 0, "", errMalformed
	}
	return start, namespace, nil
}

func scanOwners(
	ctx context.Context,
	procRoot, namespace, host, boot string,
	targets map[uint64]struct{},
	limits ownershipLimits,
) (ownershipResult, error) {
	result := ownershipResult{owners: make(map[uint64][]*v1.ProcessRef), complete: true}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if len(targets) == 0 {
		return result, nil
	}
	if host == "" || boot == "" {
		result.incomplete(
			"socket owners require readable machine and boot identities; no incomplete process references were emitted",
		)
		return result, nil
	}
	scan := ownerScan{
		result:    &result,
		namespace: namespace,
		host:      host,
		boot:      boot,
		targets:   targets,
		limits:    limits,
	}
	complete, scanErr := walkProcDirectory(ctx, procRoot, func(entry os.DirEntry) (bool, error) {
		return scan.process(ctx, procRoot, entry.Name())
	})
	result.sortOwners()
	if errors.Is(scanErr, context.Canceled) || errors.Is(scanErr, context.DeadlineExceeded) {
		return result, scanErr
	}
	if scanErr != nil {
		result.incomplete("procfs process enumeration failed or was interrupted; ownership coverage is partial")
	}
	result.complete = result.complete && complete
	return result, nil
}

func (r *ownershipResult) incomplete(issue string) {
	r.complete = false
	r.issues.add(issue)
}

func (r *ownershipResult) sortOwners() {
	for _, owners := range r.owners {
		slices.SortFunc(owners, func(a, b *v1.ProcessRef) int {
			if order := cmp.Compare(a.GetPid(), b.GetPid()); order != 0 {
				return order
			}
			if order := cmp.Compare(a.GetStartToken(), b.GetStartToken()); order != 0 {
				return order
			}
			return cmp.Compare(a.GetNamespace(), b.GetNamespace())
		})
	}
}

type ownerScan struct {
	result      *ownershipResult
	namespace   string
	host        string
	boot        string
	targets     map[uint64]struct{}
	limits      ownershipLimits
	processes   int
	tasks       int
	descriptors int
	references  int
}

func (s *ownerScan) process(ctx context.Context, procRoot, name string) (bool, error) {
	pid, valid := parseProcID(name)
	if !valid {
		return true, nil
	}
	s.processes++
	if s.processes > s.limits.processes {
		s.result.incomplete("socket ownership scan reached its visible-process limit")
		return false, nil
	}
	dir := filepath.Join(procRoot, name)
	start, pidNamespace, tokenErr := readProcessToken(dir, pid)
	if tokenErr == nil {
		return s.correlateProcess(ctx, dir, pid, start, pidNamespace)
	}
	s.result.incomplete("some process identities were inaccessible or changed; ownership coverage is partial")
	return true, nil
}

func (s *ownerScan) correlateProcess(
	ctx context.Context,
	dir string,
	pid uint32,
	start uint64,
	pidNamespace string,
) (bool, error) {
	matches, complete, scanErr := scanProcessTasks(
		ctx, dir, s.namespace, pidNamespace, s.targets, &s.tasks, &s.descriptors, s.limits,
	)
	if scanErr != nil {
		return false, scanErr
	}
	if !complete {
		s.result.incomplete(
			"some task namespaces, identities, or descriptors were inaccessible, changed, or exceeded scan limits",
		)
	}
	after, afterPIDNamespace, afterErr := readProcessToken(dir, pid)
	switch {
	case afterErr == nil && after == start && afterPIDNamespace == pidNamespace:
		if !s.addOwners(matches, pid, start, pidNamespace) {
			return false, nil
		}
		if s.descriptors >= s.limits.fds || s.tasks >= s.limits.tasks {
			s.result.incomplete("socket ownership scan reached its task or descriptor-entry limit")
			return false, nil
		}
	default:
		s.result.incomplete(
			"process lifetime or namespace changed during ownership correlation; unstable references were discarded",
		)
	}
	return true, nil
}

func (s *ownerScan) addOwners(matches map[uint64]struct{}, pid uint32, start uint64, namespace string) bool {
	if len(matches) == 0 {
		return true
	}
	owner := &v1.ProcessRef{
		HostId:     s.host,
		BootId:     s.boot,
		Namespace:  namespace,
		Pid:        pid,
		StartToken: start,
	}
	for inode := range matches {
		if s.references >= s.limits.references {
			s.result.incomplete("socket ownership scan reached its process-reference limit")
			return false
		}
		s.result.owners[inode] = append(s.result.owners[inode], owner)
		s.references++
	}
	return true
}

func parseProcID(name string) (uint32, bool) {
	id, err := strconv.ParseUint(name, 10, 32)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != name {
		return 0, false
	}
	return uint32(id), true
}

// walkProcDirectory checks cancellation between bounded pages and entries.
// Returning false from visit stops enumeration without losing prior matches.
func walkProcDirectory(
	ctx context.Context,
	path string,
	visit func(os.DirEntry) (bool, error),
) (bool, error) {
	directory, openErr := os.Open(path)
	if openErr != nil {
		return false, openErr
	}
	complete, scanErr := readProcDirectory(ctx, directory, visit)
	if closeErr := directory.Close(); closeErr != nil {
		return false, errors.Join(scanErr, closeErr)
	}
	return complete, scanErr
}

func readProcDirectory(
	ctx context.Context,
	directory *os.File,
	visit func(os.DirEntry) (bool, error),
) (bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		entries, readErr := directory.ReadDir(procDirectoryPageSize)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			proceed, visitErr := visit(entry)
			if visitErr != nil || !proceed {
				return false, visitErr
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return true, nil
			}
			return false, readErr
		}
	}
}

func scanProcessFDs(
	ctx context.Context,
	path string,
	targets map[uint64]struct{},
	scanned *int,
	limit int,
) (map[uint64]struct{}, bool, error) {
	var matches map[uint64]struct{}
	complete := true
	finished, scanErr := walkProcDirectory(ctx, path, func(entry os.DirEntry) (bool, error) {
		if *scanned >= limit {
			return false, nil
		}
		(*scanned)++
		link, readErr := os.Readlink(filepath.Join(path, entry.Name()))
		switch {
		case readErr != nil:
			complete = false
		default:
			inode, ok := parseSocketLink(link)
			if _, wanted := targets[inode]; !ok || !wanted {
				return true, nil
			}
			if matches == nil {
				matches = make(map[uint64]struct{})
			}
			matches[inode] = struct{}{}
		}
		return true, nil
	})
	if errors.Is(scanErr, context.Canceled) || errors.Is(scanErr, context.DeadlineExceeded) {
		return matches, false, scanErr
	}
	return matches, complete && finished && scanErr == nil, nil
}

// attachOwners accepts only sockets whose cookie and inode still identify the
// same live kernel object after the process scan. One inode may have many owners.
func attachOwners(socket *v1.Socket, owners ownershipResult, confirmed map[uint64]uint64) bool {
	socket.Owners = nil
	socket.OwnershipComplete = false
	inode, exists := confirmed[socket.GetCookie()]
	if !exists || inode == 0 || inode != socket.GetInode() || socket.GetCookie() == ^uint64(0) {
		return false
	}
	socket.Owners = owners.owners[inode]
	socket.OwnershipComplete = owners.complete
	return true
}

// Thread groups may contain private descriptor tables and network namespaces.
// Scan visible tasks as well as leaders, then attribute stable matches to the
// containing process identity rather than guessing that all tasks share files.
func scanProcessTasks(
	ctx context.Context,
	dir, namespace, pidNamespace string,
	targets map[uint64]struct{},
	tasks, descriptors *int,
	limits ownershipLimits,
) (map[uint64]struct{}, bool, error) {
	scan := taskScan{
		dir:          dir,
		namespace:    namespace,
		pidNamespace: pidNamespace,
		targets:      targets,
		tasks:        tasks,
		descriptors:  descriptors,
		limits:       limits,
		complete:     true,
	}
	finished, scanErr := walkProcDirectory(ctx, filepath.Join(dir, "task"), func(entry os.DirEntry) (bool, error) {
		return scan.task(ctx, entry.Name())
	})
	if errors.Is(scanErr, context.Canceled) || errors.Is(scanErr, context.DeadlineExceeded) {
		return scan.matches, false, scanErr
	}
	return scan.matches, scan.complete && finished && scanErr == nil, nil
}

type taskScan struct {
	dir          string
	namespace    string
	pidNamespace string
	targets      map[uint64]struct{}
	tasks        *int
	descriptors  *int
	limits       ownershipLimits
	matches      map[uint64]struct{}
	complete     bool
}

func (s *taskScan) task(ctx context.Context, name string) (bool, error) {
	tid, valid := parseProcID(name)
	if !valid {
		return true, nil
	}
	if *s.tasks >= s.limits.tasks {
		return false, nil
	}
	(*s.tasks)++
	task := filepath.Join(s.dir, "task", name)
	netNamespace, namespaceErr := os.Readlink(filepath.Join(task, "ns", "net"))
	switch {
	case namespaceErr != nil || !validNamespace(netNamespace, "net"):
		s.complete = false
	case netNamespace == s.namespace:
		return s.correlateTask(ctx, task, tid, netNamespace)
	}
	return true, nil
}

func (s *taskScan) correlateTask(ctx context.Context, task string, tid uint32, netNamespace string) (bool, error) {
	owned, complete, scanErr := s.descriptorsForTask(ctx, task, tid, netNamespace)
	if scanErr != nil {
		return false, scanErr
	}
	s.complete = s.complete && complete
	if s.matches == nil && len(owned) != 0 {
		s.matches = make(map[uint64]struct{}, len(owned))
	}
	for inode := range owned {
		s.matches[inode] = struct{}{}
	}
	return *s.descriptors < s.limits.fds, nil
}

func (s *taskScan) descriptorsForTask(
	ctx context.Context,
	task string,
	tid uint32,
	netNamespace string,
) (map[uint64]struct{}, bool, error) {
	before, beforePIDNamespace, beforeErr := readProcessToken(task, tid)
	if beforeErr == nil && beforePIDNamespace == s.pidNamespace {
		owned, complete, scanErr := scanProcessFDs(
			ctx, filepath.Join(task, "fd"), s.targets, s.descriptors, s.limits.fds,
		)
		if scanErr != nil {
			return nil, false, scanErr
		}
		after, afterPIDNamespace, afterErr := readProcessToken(task, tid)
		afterNamespace, namespaceErr := os.Readlink(filepath.Join(task, "ns", "net"))
		if afterErr == nil && namespaceErr == nil && before == after &&
			beforePIDNamespace == afterPIDNamespace && afterNamespace == netNamespace {
			return owned, complete, nil
		}
	}
	return nil, false, nil
}
