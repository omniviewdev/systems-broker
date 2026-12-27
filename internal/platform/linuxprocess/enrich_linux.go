//go:build linux

package linuxprocess

import (
	"bytes"
	"math"
	"os"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func (s *scan) enrich(root *os.Root, value *v1.Process, fields fieldSet) {
	data, err := s.read(root, "status", maxFileBytes)
	if err == nil {
		value.UserId, value.GroupId, err = parseCredentials(data)
	}
	if err != nil {
		s.issue(err)
	}
	if fields.executable {
		path, linkErr := s.link(root, "exe")
		if linkErr != nil {
			s.issue(linkErr)
		} else {
			value.Executable = &path
		}
	}
	if fields.arguments {
		value.Arguments, err = s.readArguments(root)
		if err != nil {
			s.issue(err)
		}
	}
	if fields.read || fields.write {
		s.enrichIO(root, value, fields)
	}
	if fields.cgroup {
		if value.Cgroup, err = s.cgroup(root); err != nil {
			s.issue(err)
		}
	}
}

// cgroup reads a process's control-group membership lines.
func (s *scan) cgroup(root *os.Root) (string, error) {
	data, err := s.read(root, "cgroup", maxFileBytes)
	if err != nil {
		return "", err
	}
	return parseCgroup(data)
}

func (s *scan) readArguments(root *os.Root) ([]string, error) {
	data, err := s.read(root, "cmdline", maxFileBytes)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return []string{}, nil
	}
	if data[len(data)-1] != 0 {
		return nil, errMalformed
	}
	data = data[:len(data)-1]
	var arguments []string
	for {
		argument, rest, more := bytes.Cut(data, []byte{0})
		if len(arguments) >= maxProcessArguments || s.arguments >= maxCollectionArguments {
			return nil, errLimit
		}
		arguments = append(arguments, string(argument))
		s.arguments++
		if !more {
			return arguments, nil
		}
		data = rest
	}
}

func (s *scan) enrichIO(root *os.Root, value *v1.Process, fields fieldSet) {
	data, err := s.read(root, "io", maxFileBytes)
	if err != nil {
		s.issue(err)
		return
	}
	read, written, err := parseIO(data)
	if err != nil {
		s.issue(err)
		return
	}
	if fields.read {
		value.ReadBytes = &read
	}
	if fields.write {
		value.WriteBytes = &written
	}
}

func parseCgroup(data []byte) (string, error) {
	if len(data) != 0 && data[len(data)-1] != '\n' {
		return "", errMalformed
	}
	value := strings.TrimSuffix(string(data), "\n")
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		if len(line) == 0 {
			return "", errMalformed
		}
		hierarchy, rest, first := bytes.Cut(line, []byte{':'})
		_, path, second := bytes.Cut(rest, []byte{':'})
		_, err := decimal32(hierarchy)
		if !first || !second || err != nil || len(path) == 0 || path[0] != '/' {
			return "", errMalformed
		}
	}
	return value, nil
}

func (s *scan) fillStats(value *v1.Process, stat *processStat, bootNS int64) error {
	value.Name, value.State, value.ParentPid = stat.name, stat.state, stat.parent
	userNS, err := ticksToNS(stat.user, s.p.hz)
	if err != nil {
		return err
	}
	systemNS, err := ticksToNS(stat.system, s.p.hz)
	if err != nil {
		return err
	}
	if stat.rssPages > math.MaxUint64/s.p.page {
		return errMalformed
	}
	// Each record owns one backing allocation for its optional stat counters.
	metrics := struct {
		user, system, rss, virtual uint64
		threads                    uint32
	}{
		user: userNS, system: systemNS, rss: stat.rssPages * s.p.page,
		virtual: stat.virtual, threads: stat.threads,
	}
	value.CpuUserNs, value.CpuSystemNs = &metrics.user, &metrics.system
	value.RssBytes, value.VirtualBytes, value.Threads = &metrics.rss, &metrics.virtual, &metrics.threads
	startNS, err := ticksToNS(stat.start, s.p.hz)
	if err != nil || startNS > math.MaxInt64 || bootNS > math.MaxInt64-int64(startNS) {
		s.issue(errMalformed)
	} else if bootNS != 0 {
		value.StartUnixNano = bootNS + int64(startNS)
	}
	return nil
}
