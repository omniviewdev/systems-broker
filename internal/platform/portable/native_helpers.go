//go:build darwin || windows

package portable

import (
	"context"
	"fmt"
	"math"
	"net"
	"slices"
	"strconv"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxNativeBytes        = 32 << 20
	maxProcesses          = 65536
	maxSockets            = 262144
	maxInterfaceAddresses = 65536
	maxInterfaces         = 4096
	maxArguments          = 32768
	maxArgumentBytes      = 1 << 20
	ipv4Family            = "ipv4"
	ipv6Family            = "ipv6"
	tcpProtocol           = "tcp"
	udpProtocol           = "udp"
)

type interfaceCounters struct {
	rxBytes, txBytes, rxPackets, txPackets, rxErrors, txErrors uint64
	rxDrops, txDrops                                           uint64
	hasDrops                                                   bool
	linkState                                                  *string
	linkSpeedBits                                              *uint64
}

func collectInterfaces(
	ctx context.Context,
	identity nativeIdentity,
	counters map[uint32]interfaceCounters,
	notes *limitations,
	includeMetadata bool,
) ([]*v1.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	if len(interfaces) > maxInterfaces {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native interface count exceeds %d", maxInterfaces)
	}
	records := make([]*v1.Record, 0, len(interfaces))
	addresses := 0
	for i := range interfaces {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		iface := &interfaces[i]
		if iface.Index <= 0 || iface.Index > math.MaxUint32 {
			notes.add("native interface with invalid index omitted")
			continue
		}
		entry := &v1.Interface{Index: uint32(iface.Index), Name: iface.Name, Namespace: identity.namespace}
		if includeMetadata {
			added, metadataErr := fillInterfaceMetadata(entry, iface, maxInterfaceAddresses-addresses, notes)
			if metadataErr != nil {
				return nil, metadataErr
			}
			addresses += added
		}
		if c, ok := counters[entry.GetIndex()]; ok {
			applyInterfaceCounters(entry, &c)
		} else {
			notes.add("counters unavailable for one or more native interfaces")
		}
		records = append(
			records,
			&v1.Record{
				Id: resourceid.Hash(
					"interface",
					identity.host,
					identity.boot,
					identity.namespace,
					strconv.Itoa(iface.Index),
				),
				Value: &v1.Record_Interface{Interface: entry},
			},
		)
	}
	return records, nil
}

// fillInterfaceMetadata sets the flags, MTU, hardware address and addresses of
// an interface. It returns how many addresses it added.
func fillInterfaceMetadata(entry *v1.Interface, iface *net.Interface, remaining int, notes *limitations) (int, error) {
	mtu := max(iface.MTU, 0)
	if iface.MTU < 0 {
		notes.add("MTU unavailable for one or more native interfaces; zero denotes an unreported value")
	}
	if mtu > math.MaxUint32 {
		return 0, extension.Status(v1.Code_INTERNAL, "native interface MTU exceeds protocol bound")
	}
	entry.Up = iface.Flags&net.FlagUp != 0
	entry.HardwareAddress, entry.Mtu = iface.HardwareAddr.String(), uint32(mtu)
	addrs, err := nativeInterfaceAddresses(iface, remaining, notes)
	if err != nil {
		return 0, err
	}
	entry.Addresses = addrs
	return len(addrs), nil
}

func applyInterfaceCounters(entry *v1.Interface, c *interfaceCounters) {
	entry.RxBytes, entry.TxBytes = c.rxBytes, c.txBytes
	entry.RxPackets, entry.TxPackets = c.rxPackets, c.txPackets
	entry.RxErrors, entry.TxErrors = new(c.rxErrors), new(c.txErrors)
	if c.hasDrops {
		entry.RxDrops, entry.TxDrops = new(c.rxDrops), new(c.txDrops)
	}
	entry.LinkState, entry.LinkSpeedBitsPerSecond = c.linkState, c.linkSpeedBits
}

func nativeInterfaceAddresses(iface *net.Interface, remaining int, notes *limitations) ([]string, error) {
	native, err := iface.Addrs()
	if err == nil {
		if len(native) > remaining {
			return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native interface address limit exceeded")
		}
		addresses := make([]string, len(native))
		for i, address := range native {
			addresses[i] = address.String()
		}
		slices.Sort(addresses)
		return addresses, nil
	}
	notes.add("addresses unavailable for one or more native interfaces")
	return nil, nil
}

func endpointKey(socket *v1.Socket) string {
	return fmt.Sprintf("%s/%s/%s/%d/%s/%d", socket.GetProtocol(), socket.GetFamily(),
		socket.GetLocalAddress(), socket.GetLocalPort(), socket.GetRemoteAddress(), socket.GetRemotePort())
}
