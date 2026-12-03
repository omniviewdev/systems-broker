// Package linuxprocess provides native Linux process inspection and pidfd actions.
package linuxprocess

import (
	"bytes"
	"errors"
	"io/fs"
	"math"
	"strconv"
	"strings"
	"time"
)

var errMalformed = errors.New("malformed proc data")

type processStat struct {
	pid, parent, threads                   uint32
	name, state                            string
	user, system, start, virtual, rssPages uint64
	minorFaults, majorFaults               uint64
	priority                               int32
}

// parseStat uses the last closing parenthesis: comm may contain spaces,
// newlines, and unbalanced parentheses. Fields after comm contain no parentheses.
func parseStat(data []byte) (processStat, error) {
	var out processStat
	open := bytes.IndexByte(data, '(')
	closing := bytes.LastIndexByte(data, ')')
	if open < 2 || closing <= open || data[open-1] != ' ' || closing+2 >= len(data) || data[closing+1] != ' ' {
		return out, errMalformed
	}
	pid, err := decimal32(bytes.TrimSpace(data[:open]))
	if err != nil || pid == 0 {
		return out, errMalformed
	}
	var fields [22][]byte
	rest := data[closing+2:]
	for i := range fields {
		rest = bytes.TrimLeft(rest, " \t\r\n")
		if len(rest) == 0 {
			return out, errMalformed
		}
		end := bytes.IndexAny(rest, " \t\r\n")
		if end < 0 {
			end = len(rest)
		}
		fields[i], rest = rest[:end], rest[end:]
	}
	if len(fields[0]) != 1 || !strings.ContainsRune("RSDZTWtXxKPI", rune(fields[0][0])) {
		return out, errMalformed
	}
	out.pid, out.name, out.state = pid, strings.ToValidUTF8(string(data[open+1:closing]), "\uFFFD"), string(fields[0])
	for _, field := range []struct {
		index int
		dst   *uint64
	}{
		{7, &out.minorFaults}, {9, &out.majorFaults},
		{11, &out.user}, {12, &out.system}, {19, &out.start},
		{20, &out.virtual}, {21, &out.rssPages},
	} {
		value, parseErr := decimal(fields[field.index])
		if parseErr != nil {
			return processStat{}, errMalformed
		}
		*field.dst = value
	}
	parent, err := decimal32(fields[1])
	if err != nil {
		return processStat{}, errMalformed
	}
	threads, err := decimal32(fields[17])
	if err != nil {
		return processStat{}, errMalformed
	}
	priority, err := strconv.ParseInt(string(fields[15]), 10, 32)
	if err != nil {
		return processStat{}, errMalformed
	}
	out.priority = int32(priority)
	out.parent, out.threads = parent, threads
	return out, nil
}

func decimal(data []byte) (uint64, error) {
	if len(data) == 0 {
		return 0, errMalformed
	}
	const radix = 10
	var value uint64
	for _, digit := range data {
		if digit < '0' || digit > '9' || value > (math.MaxUint64-uint64(digit-'0'))/radix {
			return 0, errMalformed
		}
		value = value*radix + uint64(digit-'0')
	}
	return value, nil
}

func decimal32(data []byte) (uint32, error) {
	value, err := decimal(data)
	if err != nil || value > math.MaxUint32 {
		return 0, errMalformed
	}
	return uint32(value), nil
}

func ticksToNS(ticks, hz uint64) (uint64, error) {
	if hz == 0 || hz > math.MaxUint32 || ticks/hz > math.MaxUint64/uint64(time.Second) {
		return 0, errMalformed
	}
	whole := ticks / hz * uint64(time.Second)
	fraction := ticks % hz * uint64(time.Second) / hz
	if whole > math.MaxUint64-fraction {
		return 0, errMalformed
	}
	return whole + fraction, nil
}

func parseCredentials(data []byte) (string, string, error) {
	var uid, gid string
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		key, value, ok := bytes.Cut(line, []byte{':'})
		if !ok || (!bytes.Equal(key, []byte("Uid")) && !bytes.Equal(key, []byte("Gid"))) {
			continue
		}
		credential, err := realCredential(value)
		if err != nil {
			return "", "", err
		}
		if bytes.Equal(key, []byte("Uid")) {
			if uid != "" {
				return "", "", errMalformed
			}
			uid = credential
		} else {
			if gid != "" {
				return "", "", errMalformed
			}
			gid = credential
		}
	}
	if uid == "" || gid == "" {
		return "", "", errMalformed
	}
	return uid, gid, nil
}

func realCredential(value []byte) (string, error) {
	const credentialCount = 4 // Real, effective, saved-set, and filesystem IDs.
	var realID []byte
	for i := range credentialCount {
		value = bytes.TrimLeft(value, " \t\r")
		end := bytes.IndexAny(value, " \t\r")
		if end < 0 {
			end = len(value)
		}
		field := value[:end]
		value = value[end:]
		if _, err := decimal32(field); err != nil {
			return "", err
		}
		if i == 0 {
			realID = field
		}
	}
	if len(bytes.TrimSpace(value)) != 0 {
		return "", errMalformed
	}
	return string(realID), nil
}

func parseIO(data []byte) (uint64, uint64, error) {
	var read, written uint64
	var haveRead, haveWrite bool
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		key, value, ok := bytes.Cut(line, []byte{':'})
		if !ok {
			continue
		}
		if !bytes.Equal(key, []byte("read_bytes")) && !bytes.Equal(key, []byte("write_bytes")) {
			continue
		}
		counter, e := decimal(bytes.TrimSpace(value))
		if e != nil {
			return 0, 0, errMalformed
		}
		if bytes.Equal(key, []byte("read_bytes")) {
			if haveRead {
				return 0, 0, errMalformed
			}
			read, haveRead = counter, true
		} else {
			if haveWrite {
				return 0, 0, errMalformed
			}
			written, haveWrite = counter, true
		}
	}
	if !haveRead || !haveWrite {
		return 0, 0, errMalformed
	}
	return read, written, nil
}

func parseBootTime(data []byte) (int64, error) {
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		if !bytes.HasPrefix(line, []byte("btime ")) {
			continue
		}
		seconds, err := decimal(bytes.TrimSpace(line[len("btime "):]))
		if err != nil || seconds > math.MaxInt64/uint64(time.Second) {
			return 0, errMalformed
		}
		return int64(seconds) * int64(time.Second), nil
	}
	return 0, errMalformed
}

func validNamespace(value string) bool {
	const maxNamespaceBytes = 32
	if len(value) < len("pid:[1]") || len(value) > maxNamespaceBytes || !strings.HasPrefix(value, "pid:[") ||
		value[len(value)-1] != ']' {
		return false
	}
	inode, err := decimal([]byte(value[len("pid:[") : len(value)-1]))
	return err == nil && inode != 0
}

// parseProcVisibility requires an unrestricted proc root at the observed mount.
func parseProcVisibility(data []byte) error {
	found := false
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		matched, err := parseProcMountVisibility(line)
		if err != nil {
			return err
		}
		found = found || matched
	}
	if !found {
		return errMalformed
	}
	return nil
}

func parseProcMountVisibility(line []byte) (bool, error) {
	left, right, ok := bytes.Cut(line, []byte(" - "))
	if !ok {
		return false, errMalformed
	}
	filesystem, right, ok := bytes.Cut(right, []byte{' '})
	if !ok {
		return false, errMalformed
	}
	if !bytes.Equal(filesystem, []byte("proc")) {
		return false, nil
	}
	for range 3 {
		_, left, ok = bytes.Cut(left, []byte{' '})
		if !ok {
			return false, errMalformed
		}
	}
	mountRoot, left, ok := bytes.Cut(left, []byte{' '})
	if !ok {
		return false, errMalformed
	}
	mountpoint, left, ok := bytes.Cut(left, []byte{' '})
	if !ok {
		return false, errMalformed
	}
	if !bytes.Equal(mountpoint, []byte("/proc")) && !bytes.Equal(mountpoint, []byte("/")) {
		return false, nil
	}
	options, _, _ := bytes.Cut(left, []byte{' '})
	_, superOptions, ok := bytes.Cut(right, []byte{' '})
	if !ok || len(options) == 0 || len(superOptions) == 0 {
		return false, errMalformed
	}
	if !bytes.Equal(mountRoot, []byte("/")) || restrictedProcOptions(options) ||
		restrictedProcOptions(superOptions) {
		return false, fs.ErrPermission
	}
	return true, nil
}

func restrictedProcOptions(options []byte) bool {
	for len(options) > 0 {
		option, rest, _ := bytes.Cut(options, []byte{','})
		options = rest
		key, value, _ := bytes.Cut(option, []byte{'='})
		switch string(key) {
		case "hidepid":
			if !bytes.Equal(value, []byte("0")) {
				return true
			}
		case "subset":
			if !bytes.Equal(value, []byte("all")) {
				return true
			}
		}
	}
	return false
}
