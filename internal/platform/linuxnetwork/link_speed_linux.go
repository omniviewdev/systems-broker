//go:build linux

package linuxnetwork

import (
	"os"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	bitsPerMegabit     = 1_000_000
	linkAttributeBytes = 16 // Longest sysfs ifindex, speed or duplex attribute read.
)

type linkSpeedSource interface {
	GetName() string
	GetIndex() uint32
	GetLinkState() string
}

func linuxLinkSpeed(root string, link linkSpeedSource) *uint64 {
	path, ok := linuxHardwareLinkPath(root, link)
	if !ok {
		return nil
	}
	return readLinkSpeed(path)
}

// linuxLinkProperties reads speed and duplex of a hardware link that is up. Each
// read asks the driver for its link settings (ethtool get_link_ksettings).
func linuxLinkProperties(root string, link linkSpeedSource) (*uint64, v1.InterfaceDuplex) {
	path, ok := linuxHardwareLinkPath(root, link)
	if !ok {
		return nil, v1.InterfaceDuplex_INTERFACE_DUPLEX_UNSPECIFIED
	}
	return readLinkSpeed(path), readLinkDuplex(path)
}

func linuxHardwareLinkPath(root string, link linkSpeedSource) (string, bool) {
	name := link.GetName()
	if link.GetLinkState() != "up" || name == "." || name == ".." || strings.Contains(name, "/") {
		return "", false
	}
	path := root + "/" + name
	// Software links (including veth) can report synthetic speeds; only
	// read speed on netdevs with a backing device. Also match the index to
	// the netlink cut in case sysfs membership differs or changed.
	if _, err := os.Readlink(path + "/device"); err != nil {
		return "", false
	}
	if index, ok := linuxNetworkAttribute(path + "/ifindex"); !ok || index != uint64(link.GetIndex()) {
		return "", false
	}
	return path, true
}

func readLinkSpeed(path string) *uint64 {
	mbps, ok := linuxNetworkAttribute(path + "/speed")
	if !ok || mbps == 0 || mbps == 1<<32-1 {
		return nil
	}
	return new(mbps * bitsPerMegabit)
}

func readLinkDuplex(path string) v1.InterfaceDuplex {
	data, err := readSmallFile(path+"/duplex", linkAttributeBytes)
	if err != nil {
		return v1.InterfaceDuplex_INTERFACE_DUPLEX_UNSPECIFIED
	}
	switch strings.TrimSpace(string(data)) {
	case "full":
		return v1.InterfaceDuplex_INTERFACE_DUPLEX_FULL
	case "half":
		return v1.InterfaceDuplex_INTERFACE_DUPLEX_HALF
	default:
		return v1.InterfaceDuplex_INTERFACE_DUPLEX_UNSPECIFIED
	}
}

func linuxNetworkAttribute(path string) (uint64, bool) {
	data, err := readSmallFile(path, linkAttributeBytes)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
	return n, err == nil
}
