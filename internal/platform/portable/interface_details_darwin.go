//go:build darwin

package portable

import (
	"context"
	"encoding/binary"
	"strconv"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const maxInterfaceDetailBytes = 1 << 20
const interfaceDetailsCFUTF8 = 0x08000100

type darwinConfiguration struct {
	copyInterfaces func() uintptr
	bsdName        func(uintptr) uintptr
	interfaceType  func(uintptr) uintptr
	count          func(uintptr) int64
	at             func(uintptr, int64) uintptr
	stringBytes    func(uintptr, *byte, int64, uint32) bool
	release        func(uintptr)
}

//nolint:gochecknoglobals // Native symbols and their libraries live for the process lifetime.
var loadDarwinConfiguration = sync.OnceValues(newDarwinConfiguration)

func newDarwinConfiguration() (*darwinConfiguration, error) {
	const frameworks = "/System/Library/Frameworks/"
	const flags = purego.RTLD_NOW | purego.RTLD_LOCAL
	cf, err := purego.Dlopen(frameworks+"CoreFoundation.framework/CoreFoundation", flags)
	if err != nil {
		return nil, err
	}
	sc, err := purego.Dlopen(frameworks+"SystemConfiguration.framework/SystemConfiguration", flags)
	if err != nil {
		_ = purego.Dlclose(cf)
		return nil, err
	}
	cfg := &darwinConfiguration{}
	for _, binding := range [...]struct {
		handle uintptr
		name   string
		fn     any
	}{
		{sc, "SCNetworkInterfaceCopyAll", &cfg.copyInterfaces},
		{sc, "SCNetworkInterfaceGetBSDName", &cfg.bsdName},
		{sc, "SCNetworkInterfaceGetInterfaceType", &cfg.interfaceType},
		{cf, "CFArrayGetCount", &cfg.count},
		{cf, "CFArrayGetValueAtIndex", &cfg.at},
		{cf, "CFStringGetCString", &cfg.stringBytes},
		{cf, "CFRelease", &cfg.release},
	} {
		address, bindErr := purego.Dlsym(binding.handle, binding.name)
		if bindErr != nil {
			_ = purego.Dlclose(sc)
			_ = purego.Dlclose(cf)
			return nil, bindErr
		}
		purego.RegisterFunc(binding.fn, address)
	}
	return cfg, nil
}

func darwinConfigurationKinds(ctx context.Context, m *v1.Metadata) map[string]v1.InterfaceKind {
	cfg, err := loadDarwinConfiguration()
	if err != nil {
		m.Partial = true
		m.Limitations = append(m.Limitations, "native network interface configuration unavailable")
		return nil
	}
	interfaces := cfg.copyInterfaces()
	if interfaces == 0 {
		m.Partial = true
		m.Limitations = append(m.Limitations, "native network interface configuration unavailable")
		return nil
	}
	defer cfg.release(interfaces)
	count := cfg.count(interfaces)
	if count > devicedetails.MaxDevices {
		count = devicedetails.MaxDevices
		m.Partial = true
		m.Limitations = append(m.Limitations, "native network interface configuration exceeded the device bound")
	}
	kinds := make(map[string]v1.InterfaceKind, int(count))
	for i := int64(0); i < count && ctx.Err() == nil; i++ {
		entry := cfg.at(interfaces, i)
		if entry == 0 {
			continue
		}
		name, kind := cfg.bsdName(entry), cfg.interfaceType(entry)
		var nameBytes [unix.IFNAMSIZ]byte
		var kindBytes [32]byte
		if name == 0 || kind == 0 ||
			!cfg.stringBytes(name, &nameBytes[0], int64(len(nameBytes)), interfaceDetailsCFUTF8) ||
			!cfg.stringBytes(kind, &kindBytes[0], int64(len(kindBytes)), interfaceDetailsCFUTF8) {
			continue
		}
		bsdName := unix.ByteSliceToString(nameBytes[:])
		observed := configurationLinkKind(unix.ByteSliceToString(kindBytes[:]))
		if existing, seen := kinds[bsdName]; seen && existing != observed {
			observed = v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED
		}
		kinds[bsdName] = observed
	}
	return kinds
}

func configurationLinkKind(nativeType string) v1.InterfaceKind {
	switch nativeType {
	case "IEEE80211":
		return v1.InterfaceKind_INTERFACE_KIND_WIFI
	case "Ethernet":
		return v1.InterfaceKind_INTERFACE_KIND_ETHERNET
	case "Bridge":
		return v1.InterfaceKind_INTERFACE_KIND_BRIDGE
	case "6to4", "IPSec", "L2TP", "PPTP":
		return v1.InterfaceKind_INTERFACE_KIND_TUNNEL
	default:
		return v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED
	}
}

func nativeLinkKind(linkType uint8, flags int32, configured v1.InterfaceKind) v1.InterfaceKind {
	switch {
	case flags&unix.IFF_LOOPBACK != 0 || linkType == unix.IFT_LOOP:
		return v1.InterfaceKind_INTERFACE_KIND_LOOPBACK
	case linkType == unix.IFT_BRIDGE:
		return v1.InterfaceKind_INTERFACE_KIND_BRIDGE
	case linkType == unix.IFT_GIF || linkType == unix.IFT_STF:
		return v1.InterfaceKind_INTERFACE_KIND_TUNNEL
	case linkType == unix.IFT_OTHER && flags&unix.IFF_POINTOPOINT != 0:
		// Darwin's native user tunnels expose an otherwise untyped point-to-point link.
		return v1.InterfaceKind_INTERFACE_KIND_TUNNEL
	case linkType == unix.IFT_ETHER:
		// Wi-Fi and several virtual links report IFT_ETHER; it is not a medium.
		return configured
	case configured == v1.InterfaceKind_INTERFACE_KIND_TUNNEL:
		return configured
	default:
		return v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED
	}
}

// InterfaceDetails returns the native classification probe without using the traffic collector.
func InterfaceDetails() extension.Probe {
	return devicedetails.Network(collectInterfaceDetails)
}

func collectInterfaceDetails(ctx context.Context, b *v1.Batch) error {
	api, err := loadDarwin()
	if err != nil {
		return err
	}
	identity, err := api.identity(ctx)
	if err != nil {
		return err
	}
	m := b.GetMetadata()
	m.HostId, m.BootId, m.Namespace = identity.host, identity.boot, identity.namespace
	kinds := darwinConfigurationKinds(ctx, m)
	buffer, err := api.readSysctl(ctx, []int32{unix.CTL_NET, unix.AF_ROUTE, 0, unix.AF_LINK, unix.NET_RT_IFLIST2, 0},
		maxInterfaceDetailBytes)
	if err != nil {
		return err
	}
	mediaFD, _ := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if mediaFD >= 0 {
		defer unix.Close(mediaFD)
	}
	return appendInterfaceDetails(ctx, b, buffer, kinds, mediaFD)
}

// darwinLinkMessage is one RTM_IFINFO2 message with its decoded link address.
// header and link point into the message buffer.
type darwinLinkMessage struct {
	header *unix.IfMsghdr2
	link   []byte
	name   string
}

// nextRouteMessage splits the first routing message off buffer.
func nextRouteMessage(buffer []byte) ([]byte, []byte, error) {
	if len(buffer) < darwinMessagePrefixSize {
		return nil, nil, unix.EIO
	}
	size := int(binary.LittleEndian.Uint16(buffer))
	if size < darwinMessagePrefixSize || size > len(buffer) || buffer[2] != unix.RTM_VERSION {
		return nil, nil, unix.EIO
	}
	return buffer[:size], buffer[size:], nil
}

// decodeLinkMessage decodes an RTM_IFINFO2 message. It reports false for a
// message whose link name is absent, malformed or does not match its index.
func decodeLinkMessage(message []byte) (darwinLinkMessage, bool, error) {
	const headerSize = int(unsafe.Sizeof(unix.IfMsghdr2{}))
	if len(message) < headerSize {
		return darwinLinkMessage{}, false, unix.EIO
	}
	header := (*unix.IfMsghdr2)(unsafe.Pointer(&message[0]))
	addresses, err := darwinRouteAddresses(message[headerSize:], header.Addrs)
	if err != nil {
		return darwinLinkMessage{}, false, err
	}
	link := addresses[unix.RTAX_IFP]
	if len(link) < darwinLinkAddressOffset || link[darwinSockaddrFamilyOffset] != unix.AF_LINK ||
		header.Index == 0 || binary.LittleEndian.Uint16(link[2:]) != header.Index {
		return darwinLinkMessage{}, false, nil
	}
	end := darwinLinkAddressOffset + int(link[darwinLinkNameLengthOffset])
	if end > len(link) || end == darwinLinkAddressOffset || end-darwinLinkAddressOffset >= unix.IFNAMSIZ {
		return darwinLinkMessage{}, false, nil
	}
	if !darwinDetailsBSDName(link[darwinLinkAddressOffset:end]) {
		return darwinLinkMessage{}, false, nil
	}
	return darwinLinkMessage{header: header, link: link, name: string(link[darwinLinkAddressOffset:end])}, true, nil
}

func appendInterfaceDetails(
	ctx context.Context,
	b *v1.Batch,
	buffer []byte,
	kinds map[string]v1.InterfaceKind,
	mediaFD int,
) error {
	for len(buffer) != 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		message, rest, err := nextRouteMessage(buffer)
		if err != nil {
			return err
		}
		buffer = rest
		if message[darwinMessageTypeOffset] != unix.RTM_IFINFO2 {
			continue
		}
		decoded, ok, err := decodeLinkMessage(message)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		header := decoded.header
		kind := nativeLinkKind(header.Data.Type, header.Flags, kinds[decoded.name])
		if kind == v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED && !b.GetMetadata().GetPartial() {
			b.Metadata.Partial = true
			b.Metadata.Limitations = append(
				b.Metadata.Limitations,
				"some link kinds are not verified by native link attributes",
			)
		}
		if len(b.GetRecords()) == devicedetails.MaxDevices {
			b.Metadata.Partial = true
			b.Metadata.EnumerationComplete = new(false)
			b.Metadata.Limitations = append(
				b.Metadata.Limitations,
				"native network interface details exceeded the device bound",
			)
			break
		}
		details := &v1.InterfaceDetails{Index: uint32(header.Index), Name: decoded.name, Kind: kind}
		if mediaFD >= 0 {
			details.LinkState, details.LinkSpeedBitsPerSecond = darwinLinkHealth(mediaFD, header, decoded.link)
		}
		b.Records = append(b.Records, &v1.Record{
			Id: strconv.Itoa(int(header.Index)), Value: &v1.Record_InterfaceDetails{InterfaceDetails: details},
		})
	}
	return ctx.Err()
}

func darwinDetailsBSDName(raw []byte) bool {
	for i, c := range raw {
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		suffix := i > 0 && ((c >= '0' && c <= '9') || c == '_' || c == '-')
		if !letter && !suffix {
			return false
		}
	}
	return true
}
