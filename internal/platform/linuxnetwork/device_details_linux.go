//go:build linux

package linuxnetwork

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"runtime"
	"strconv"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// InterfaceDetails returns link type evidence separately from traffic sampling.
func InterfaceDetails() extension.Probe { return devicedetails.Network(collectInterfaceDetails) }

func collectInterfaceDetails(ctx context.Context, b *v1.Batch) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	namespace, err := currentNetworkNamespace()
	if err != nil {
		return err
	}
	m := b.GetMetadata()
	m.Namespace, m.HostId, m.BootId = namespace, readHostID(), readIdentityFile("/proc/sys/kernel/random/boot_id")
	c := collection{metadata: m}
	if m.GetHostId() == "" || m.GetBootId() == "" {
		c.issues.add("machine or boot identity is unavailable; identity metadata is partial")
	}
	defer func() {
		m.EnumerationComplete = new(!c.membershipIncomplete)
		m.Partial, m.Limitations = len(c.issues.values) != 0, c.issues.values
	}()
	s := newNetlinkSession(ctx, unix.NETLINK_ROUTE)
	defer closeCollectionSession(s, &c)
	var request [ifInfoRequestSize]byte
	err = s.dump(rtmGetLink, request[:], func(kind uint16, body []byte) error {
		if kind != rtmNewLink {
			return errMalformed
		}
		if len(b.GetRecords()) == devicedetails.MaxDevices {
			return errRecordLimit
		}
		link, decodeInterfaceDetailsErr := decodeInterfaceDetails(body)
		if decodeInterfaceDetailsErr != nil {
			return decodeInterfaceDetailsErr
		}
		if link.GetKind() == v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED {
			c.issues.add("some link kinds are not verified by native link attributes")
		}
		link.LinkSpeedBitsPerSecond = linuxLinkSpeed("/sys/class/net", link)
		b.Records = append(b.GetRecords(), &v1.Record{
			Id:    strconv.FormatUint(uint64(link.GetIndex()), 10),
			Value: &v1.Record_InterfaceDetails{InterfaceDetails: link},
		})
		return nil
	})
	if err != nil && len(b.GetRecords()) == 0 {
		return nativeError(err, "interface details dump")
	}
	if err = c.result("interface details dump", err); err != nil {
		return err
	}
	b.Records = c.uniqueRecords(b.GetRecords())
	return nil
}

// interfaceDetailsAttributes accumulates the attributes of one RTM_NEWLINK message.
type interfaceDetailsAttributes struct {
	out             *v1.InterfaceDetails
	driverKind, bus []byte
	wireless        bool
}

// attribute records one link attribute.
func (d *interfaceDetailsAttributes) attribute(kind uint16, value []byte) error {
	switch kind {
	case iflaIfName:
		var err error
		d.out.Name, err = decodeInterfaceName(value)
		return err
	case iflaOperState:
		if len(value) == 1 {
			d.out.LinkState = decodeLinkState(value[0])
		}
	case unix.IFLA_LINKINFO:
		return walkAttributes(value, d.linkInfoAttribute)
	case unix.IFLA_WIRELESS:
		d.wireless = len(value) != 0
	case unix.IFLA_PARENT_DEV_BUS_NAME:
		var ok bool
		d.bus, ok = bytes.CutSuffix(value, []byte{0})
		if !ok {
			return errMalformed
		}
	}
	return nil
}

// linkInfoAttribute records the link kind from a nested IFLA_LINKINFO attribute.
func (d *interfaceDetailsAttributes) linkInfoAttribute(kind uint16, value []byte) error {
	if kind == unix.IFLA_INFO_KIND {
		var ok bool
		d.driverKind, ok = bytes.CutSuffix(value, []byte{0})
		if !ok {
			return errMalformed
		}
	}
	return nil
}

func decodeInterfaceDetails(data []byte) (*v1.InterfaceDetails, error) {
	if len(data) < ifInfoSize {
		return nil, errMalformed
	}
	index := binary.NativeEndian.Uint32(data[ifInfoIndexOffset:])
	if index == 0 || index > math.MaxInt32 {
		return nil, errMalformed
	}
	out := &v1.InterfaceDetails{Index: index}
	d := interfaceDetailsAttributes{out: out}
	err := walkAttributes(data[ifInfoSize:], d.attribute)
	if err != nil || out.GetName() == "" {
		return nil, errMalformed
	}
	const ifInfoTypeOffset = 2
	hardware := binary.NativeEndian.Uint16(data[ifInfoTypeOffset:])
	flags := binary.NativeEndian.Uint32(data[ifInfoFlagsOffset:])
	out.Kind = interfaceKind(hardware, flags, d.wireless, string(d.driverKind), string(d.bus))
	return out, nil
}

func interfaceKind(hardware uint16, flags uint32, wireless bool, driverKind, bus string) v1.InterfaceKind {
	if hardware == unix.ARPHRD_LOOPBACK && flags&unix.IFF_LOOPBACK != 0 {
		return v1.InterfaceKind_INTERFACE_KIND_LOOPBACK
	}
	if wireless || hardware == unix.ARPHRD_IEEE80211 || hardware == unix.ARPHRD_IEEE80211_PRISM ||
		hardware == unix.ARPHRD_IEEE80211_RADIOTAP {
		return v1.InterfaceKind_INTERFACE_KIND_WIFI
	}
	switch driverKind {
	case linkKindBridge:
		return v1.InterfaceKind_INTERFACE_KIND_BRIDGE
	case "tun", "wireguard", "vxlan", "geneve", "gre", "gretap", "ip6gre", "ip6gretap", "erspan", "ip6erspan",
		"ipip", "sit", "ip6tnl", "vti", "vti6", "xfrm":
		return v1.InterfaceKind_INTERFACE_KIND_TUNNEL
	}
	switch hardware {
	case unix.ARPHRD_TUNNEL, unix.ARPHRD_TUNNEL6, unix.ARPHRD_SIT, unix.ARPHRD_IPGRE, unix.ARPHRD_IP6GRE:
		return v1.InterfaceKind_INTERFACE_KIND_TUNNEL
	case unix.ARPHRD_ETHER:
		// Ordinary Wi-Fi interfaces can also report ARPHRD_ETHER. Require
		// supporting link-kind or transport evidence, never a name heuristic.
		switch driverKind {
		case "veth", linkKindBond, "team", "vlan", "macvlan", "macvtap":
			return v1.InterfaceKind_INTERFACE_KIND_ETHERNET
		case "":
			if bus == "virtio" || bus == "xen" || bus == "vmbus" {
				return v1.InterfaceKind_INTERFACE_KIND_ETHERNET
			}
		}
	}
	return v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED
}
