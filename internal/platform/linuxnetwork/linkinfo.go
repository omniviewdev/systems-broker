package linuxnetwork

import (
	"encoding/binary"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// IFLA_INFO_* and the per-kind attribute numbers from include/uapi/linux/if_link.h.
const (
	iflaInfoKind      = 1
	iflaInfoData      = 2
	iflaInfoSlaveKind = 4
	iflaInfoSlaveData = 5

	iflaBondMode         = 1
	iflaBondActiveSlave  = 2
	iflaBondMiimon       = 3
	iflaBondMinLinks     = 18
	iflaBondADInfo       = 23
	iflaBondADAggregator = 1
	iflaBondADNumPorts   = 2

	iflaBondSlaveState            = 1
	iflaBondSlaveMIIStatus        = 2
	iflaBondSlaveLinkFailureCount = 3
	iflaBondSlaveADAggregatorID   = 6

	iflaBridgeSTPState        = 5
	iflaBridgeVLANFiltering   = 7
	iflaBridgeVLANDefaultPVID = 39
	iflaBridgePortState       = 1

	iflaVLANID       = 1
	iflaVLANProtocol = 5

	ethernetVLAN8021Q  = 0x8100
	ethernetVLAN8021AD = 0x88a8

	maxLinkKindBytes = 32

	linkKindBond   = "bond"
	linkKindBridge = "bridge"
)

// linkInfo holds the nested IFLA_LINKINFO attributes of one link.
type linkInfo struct {
	kind, memberKind string
	data, memberData []byte
}

// decodeLinkInfo sets the link and member kinds and the kind-specific messages.
// A malformed nest leaves every field it would have set absent.
func decodeLinkInfo(out *v1.Interface, data []byte) {
	var info linkInfo
	err := walkAttributes(data, func(kind uint16, value []byte) error {
		switch kind {
		case iflaInfoKind:
			info.kind = decodeLinkKind(value)
		case iflaInfoData:
			info.data = value
		case iflaInfoSlaveKind:
			info.memberKind = decodeLinkKind(value)
		case iflaInfoSlaveData:
			info.memberData = value
		}
		return nil
	})
	if err != nil {
		return
	}
	if info.kind != "" {
		out.LinkKind = new(info.kind)
	}
	if info.memberKind != "" {
		out.MemberKind = new(info.memberKind)
	}
	switch info.kind {
	case linkKindBond:
		out.Bond = decodeBond(info.data)
	case linkKindBridge:
		out.Bridge = decodeBridge(info.data)
	case "vlan":
		out.Vlan = decodeVLAN(info.data)
	}
	switch info.memberKind {
	case linkKindBond:
		out.BondMember = decodeBondMember(info.memberData)
	case linkKindBridge:
		out.BridgePort = decodeBridgePort(info.memberData)
	}
}

// decodeLinkKind accepts the short lower-case driver names rtnetlink uses.
func decodeLinkKind(value []byte) string {
	if len(value) < 2 || len(value) > maxLinkKindBytes || value[len(value)-1] != 0 {
		return ""
	}
	name := value[:len(value)-1]
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' && c != '.' {
			return ""
		}
	}
	return string(name)
}

func nativeU8(value []byte) (uint8, bool) {
	if len(value) != 1 {
		return 0, false
	}
	return value[0], true
}

func nativeU16(value []byte) (uint16, bool) {
	if len(value) != nativeU16Size {
		return 0, false
	}
	return binary.NativeEndian.Uint16(value), true
}

func decodeBond(data []byte) *v1.BondInfo {
	out := &v1.BondInfo{}
	err := walkAttributes(data, func(kind uint16, value []byte) error {
		switch kind {
		case iflaBondMode:
			if mode, ok := nativeU8(value); ok {
				out.Mode = bondMode(mode)
			}
		case iflaBondActiveSlave:
			if index := optionalU32(value); index != nil && *index != 0 {
				out.ActiveMemberIndex = index
			}
		case iflaBondMiimon:
			out.MiiMonitorMs = optionalU32(value)
		case iflaBondMinLinks:
			out.MinLinks = optionalU32(value)
		case iflaBondADInfo:
			return walkAttributes(value, func(kind uint16, value []byte) error {
				n, ok := nativeU16(value)
				switch {
				case !ok:
				case kind == iflaBondADAggregator:
					out.LacpAggregatorId = new(uint32(n))
				case kind == iflaBondADNumPorts:
					out.LacpPorts = new(uint32(n))
				}
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return nil
	}
	return out
}

func bondMode(mode uint8) v1.BondMode {
	if mode > uint8(v1.BondMode_BOND_MODE_BALANCE_ALB-1) {
		return v1.BondMode_BOND_MODE_UNSPECIFIED
	}
	// Kernel modes 0-6 are declared in the same order, offset by the unspecified zero.
	return v1.BondMode(mode + 1)
}

func decodeBondMember(data []byte) *v1.BondMember {
	out := &v1.BondMember{}
	err := walkAttributes(data, func(kind uint16, value []byte) error {
		switch kind {
		case iflaBondSlaveState:
			if state, ok := nativeU8(value); ok && state <= 1 {
				out.State = v1.BondMemberState(state + 1)
			}
		case iflaBondSlaveMIIStatus:
			if link, ok := nativeU8(value); ok && link <= uint8(v1.BondMemberLink_BOND_MEMBER_LINK_BACK-1) {
				out.Link = v1.BondMemberLink(link + 1)
			}
		case iflaBondSlaveLinkFailureCount:
			out.LinkFailures = optionalU32(value)
		case iflaBondSlaveADAggregatorID:
			if id, ok := nativeU16(value); ok {
				out.LacpAggregatorId = new(uint32(id))
			}
		}
		return nil
	})
	if err != nil {
		return nil
	}
	return out
}

func decodeBridge(data []byte) *v1.BridgeInfo {
	out := &v1.BridgeInfo{}
	err := walkAttributes(data, func(kind uint16, value []byte) error {
		switch kind {
		case iflaBridgeSTPState:
			if state := optionalU32(value); state != nil {
				out.StpEnabled = new(*state != 0)
			}
		case iflaBridgeVLANFiltering:
			if filtering, ok := nativeU8(value); ok {
				out.VlanFiltering = new(filtering != 0)
			}
		case iflaBridgeVLANDefaultPVID:
			if pvid, ok := nativeU16(value); ok {
				out.DefaultPvid = new(uint32(pvid))
			}
		}
		return nil
	})
	if err != nil {
		return nil
	}
	return out
}

func decodeBridgePort(data []byte) *v1.BridgePort {
	out := &v1.BridgePort{}
	err := walkAttributes(data, func(kind uint16, value []byte) error {
		if kind == iflaBridgePortState {
			if state, ok := nativeU8(value); ok && state <= uint8(v1.BridgePortState_BRIDGE_PORT_STATE_BLOCKING-1) {
				out.State = v1.BridgePortState(state + 1)
			}
		}
		return nil
	})
	if err != nil {
		return nil
	}
	return out
}

func decodeVLAN(data []byte) *v1.VlanInfo {
	var id *uint32
	var protocol *string
	err := walkAttributes(data, func(kind uint16, value []byte) error {
		switch kind {
		case iflaVLANID:
			if n, ok := nativeU16(value); ok {
				id = new(uint32(n))
			}
		case iflaVLANProtocol:
			// The protocol is in network byte order.
			if len(value) == nativeU16Size {
				switch binary.BigEndian.Uint16(value) {
				case ethernetVLAN8021Q:
					protocol = new("802.1Q")
				case ethernetVLAN8021AD:
					protocol = new("802.1ad")
				}
			}
		}
		return nil
	})
	if err != nil || id == nil {
		return nil
	}
	return &v1.VlanInfo{Id: *id, Protocol: protocol}
}
