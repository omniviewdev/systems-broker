//go:build darwin

package portable //nolint:testpackage // Private native link-health helpers need native fixtures.

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinLinkHealthUsesReportedMediaAndLineSpeed(t *testing.T) {
	t.Parallel()
	const up = darwinMediaValid | darwinMediaActive
	for _, tc := range []struct {
		name, state string
		status      uint32
		medium      uint32
		typ         uint8
		flags       int32
		baud, speed uint64
	}{
		{name: "active Wi-Fi", state: "up", status: up, medium: darwinMediaWiFi, typ: unix.IFT_ETHER, baud: 53_950_000, speed: 53_950_000},
		{name: "active Ethernet", state: "up", status: up, medium: darwinMediaEther, typ: unix.IFT_ETHER, baud: 2_500_000_000, speed: 2_500_000_000},
		{name: "no reported speed", state: "up", status: up, medium: darwinMediaWiFi, typ: unix.IFT_ETHER},
		{name: "inactive reports no speed", state: "down", status: darwinMediaValid, medium: darwinMediaEther, typ: unix.IFT_ETHER, baud: 1_000_000_000},
		{name: "unknown media status", status: darwinMediaActive, medium: darwinMediaEther, typ: unix.IFT_ETHER, baud: 1_000_000_000},
		{name: "bridge placeholder", state: "up", status: up, medium: darwinMediaEther, typ: unix.IFT_BRIDGE, baud: 1_000_000_000},
		{name: "loopback placeholder", state: "up", status: up, medium: darwinMediaEther, typ: unix.IFT_ETHER, flags: unix.IFF_LOOPBACK, baud: 1_000_000_000},
	} {
		header := unix.IfMsghdr2{Flags: tc.flags, Data: unix.IfData64{Type: tc.typ, Baudrate: tc.baud}}
		state, speed := darwinReportedLinkHealth(&header, tc.status, tc.medium)
		if tc.state == "" && state != nil || tc.state != "" && (state == nil || *state != tc.state) {
			t.Errorf("%s: state %v, want %q (empty means absent)", tc.name, state, tc.state)
		}
		if tc.speed == 0 && speed != nil || tc.speed != 0 && (speed == nil || *speed != tc.speed) {
			t.Errorf("%s: speed %v, want %d (zero means absent)", tc.name, speed, tc.speed)
		}
	}
}
