//go:build linux

package linuxnetwork

import (
	"os"
	"strconv"
	"strings"
)

const (
	bitsPerMegabit     = 1_000_000
	linkAttributeBytes = 16 // Longest sysfs ifindex or speed attribute read.
)

type linkSpeedSource interface {
	GetName() string
	GetIndex() uint32
	GetLinkState() string
}

func linuxLinkSpeed(root string, link linkSpeedSource) *uint64 {
	name := link.GetName()
	if link.GetLinkState() != "up" || name == "." || name == ".." || strings.Contains(name, "/") {
		return nil
	}
	path := root + "/" + name
	// Software links (including veth) can report synthetic speeds; only
	// read speed on netdevs with a backing device. Also match the index to
	// the netlink cut in case sysfs membership differs or changed.
	if _, err := os.Readlink(path + "/device"); err != nil {
		return nil
	}
	if index, ok := linuxNetworkAttribute(path + "/ifindex"); !ok || index != uint64(link.GetIndex()) {
		return nil
	}
	mbps, ok := linuxNetworkAttribute(path + "/speed")
	if !ok || mbps == 0 || mbps == 1<<32-1 {
		return nil
	}
	return new(mbps * bitsPerMegabit)
}

func linuxNetworkAttribute(path string) (uint64, bool) {
	data, err := readSmallFile(path, linkAttributeBytes)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
	return n, err == nil
}
