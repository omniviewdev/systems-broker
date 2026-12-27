//go:build linux

package linuxcgroup

import (
	"bytes"
	"strconv"
)

const (
	hierarchyMountPoint = "/sys/fs/cgroup"
	unifiedType         = "cgroup2"
)

// Hierarchy reasons are fixed strings so a consumer can tell each unsupported
// layout apart without parsing native text.
const (
	ReasonLegacy    = "cgroup v1 hierarchy: only cgroup v1 controllers are mounted"
	ReasonHybrid    = "hybrid cgroup hierarchy: controllers are on cgroup v1 mounts beside a cgroup2 mount"
	ReasonUnmounted = "no cgroup2 filesystem is mounted at " + hierarchyMountPoint
	ReasonSubtree   = "the cgroup2 mount at " + hierarchyMountPoint + " is a subtree, not the cgroup namespace root"
)

// hierarchyError reports a mounted layout this probe does not read.
type hierarchyError struct{ reason string }

func (e *hierarchyError) Error() string { return e.reason }

// unifiedMount identifies the verified cgroup2 mount at /sys/fs/cgroup.
type unifiedMount struct {
	id           uint64
	major, minor uint32
}

// findUnifiedMount classifies the broker's mount table. Only a cgroup2 mount of
// the namespace root at /sys/fs/cgroup is unified. A cgroup2 mount elsewhere
// beside v1 controller mounts is hybrid; v1 mounts alone are legacy.
func findUnifiedMount(mountinfo []byte) (unifiedMount, error) {
	var top struct {
		fsType, root string
		mount        unifiedMount
		found        bool
	}
	var legacy, unified bool
	for line := range bytes.SplitSeq(mountinfo, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		pre, post, ok := bytes.Cut(line, []byte(" - "))
		fields := bytes.Fields(pre)
		after := bytes.Fields(post)
		if !ok || len(fields) < 5 || len(after) < 1 {
			return unifiedMount{}, ErrMalformed
		}
		fsType := string(after[0])
		switch fsType {
		case "cgroup":
			legacy = true
		case unifiedType:
			unified = true
		}
		if UnescapeMountPath(string(fields[4])) != hierarchyMountPoint {
			continue
		}
		id, err := strconv.ParseUint(string(fields[0]), 10, 64)
		if err != nil {
			return unifiedMount{}, ErrMalformed
		}
		major, minor, err := parseDeviceNumber(fields[2])
		if err != nil {
			return unifiedMount{}, err
		}
		// Later lines are mounted over earlier ones at the same point.
		top.fsType, top.root, top.found = fsType, UnescapeMountPath(string(fields[3])), true
		top.mount = unifiedMount{id: id, major: major, minor: minor}
	}
	switch {
	case top.found && top.fsType == unifiedType && top.root == "/":
		return top.mount, nil
	case top.found && top.fsType == unifiedType:
		return unifiedMount{}, &hierarchyError{ReasonSubtree}
	case legacy && unified:
		return unifiedMount{}, &hierarchyError{ReasonHybrid}
	case legacy:
		return unifiedMount{}, &hierarchyError{ReasonLegacy}
	default:
		return unifiedMount{}, &hierarchyError{ReasonUnmounted}
	}
}
