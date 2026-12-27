//go:build linux

package linuxnetwork

import (
	"os"
	"strconv"
	"strings"
	"sync"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	bitsPerMegabit     = 1_000_000
	linkAttributeBytes = 16 // Longest sysfs ifindex, speed or duplex attribute read.
	maxDuplexEntries   = 4096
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

// linuxLinkProperties reads speed and duplex of a hardware link that is up. Each sysfs
// read asks the driver for its link settings (ethtool get_link_ksettings). Speed is read
// on every poll; duplex is read again only after the carrier changed, because a link
// renegotiates duplex only when it goes down and up.
func linuxLinkProperties(root string, link *v1.Interface, cache *duplexCache) (*uint64, v1.InterfaceDuplex) {
	path, ok := linuxHardwareLinkPath(root, link)
	if !ok {
		return nil, v1.InterfaceDuplex_INTERFACE_DUPLEX_UNSPECIFIED
	}
	return readLinkSpeed(path), cache.duplex(path, link)
}

type duplexKey struct {
	name  string
	index uint32
}

type duplexEntry struct {
	carrierChanges uint32
	duplex         v1.InterfaceDuplex
}

// duplexCache remembers duplex per link and carrier change count.
type duplexCache struct {
	mu      sync.Mutex
	entries map[duplexKey]duplexEntry
}

func newDuplexCache() *duplexCache { return &duplexCache{entries: make(map[duplexKey]duplexEntry)} }

// Interface collections share one cache, so concurrent watches do not repeat reads.
//
//nolint:gochecknoglobals // Process-wide cache bounds driver calls across collections.
var linkDuplex = newDuplexCache()

func (c *duplexCache) duplex(path string, link *v1.Interface) v1.InterfaceDuplex {
	key := duplexKey{link.GetName(), link.GetIndex()}
	if link.CarrierChanges == nil {
		return readLinkDuplex(path)
	}
	c.mu.Lock()
	entry, ok := c.entries[key]
	c.mu.Unlock()
	if ok && entry.carrierChanges == link.GetCarrierChanges() {
		return entry.duplex
	}
	duplex := readLinkDuplex(path)
	if duplex == v1.InterfaceDuplex_INTERFACE_DUPLEX_UNSPECIFIED {
		return duplex // Unknown or unreadable: ask again on the next poll.
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= maxDuplexEntries {
		clear(c.entries) // Links come and go; start again rather than grow.
	}
	c.entries[key] = duplexEntry{carrierChanges: link.GetCarrierChanges(), duplex: duplex}
	return duplex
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
