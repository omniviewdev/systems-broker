//go:build linux

//nolint:testpackage // Private netlink envelopes and budgets require deterministic fixtures without native syscalls.
package linuxnetwork

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestInterfaceDetailsVerifyNativeLinkKind(t *testing.T) {
	t.Parallel()
	body := testPayload(ifInfoSize, testAttribute(iflaIfName, []byte("adapter\x00")),
		testAttribute(unix.IFLA_PARENT_DEV_BUS_NAME, []byte("virtio\x00")))
	binary.NativeEndian.PutUint16(body[2:], unix.ARPHRD_ETHER)
	binary.NativeEndian.PutUint32(body[ifInfoIndexOffset:], 2)
	link, err := decodeInterfaceDetails(body)
	if err != nil || link.GetKind() != v1.InterfaceKind_INTERFACE_KIND_ETHERNET {
		t.Fatalf("virtio Ethernet not classified from kernel attributes: %v %v", link, err)
	}
	unknown := testPayload(ifInfoSize, testAttribute(iflaIfName, []byte("eth0\x00")))
	copy(unknown[:ifInfoSize], body[:ifInfoSize])
	link, err = decodeInterfaceDetails(unknown)
	if err != nil || link.GetKind() != v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED {
		t.Fatalf("Ethernet inferred from name or shared ARP type: %v %v", link, err)
	}
	bridge := slices.Concat(unknown, testAttribute(unix.IFLA_LINKINFO,
		testAttribute(unix.IFLA_INFO_KIND, []byte("bridge\x00"))))
	link, err = decodeInterfaceDetails(bridge)
	if err != nil || link.GetKind() != v1.InterfaceKind_INTERFACE_KIND_BRIDGE {
		t.Fatalf("nested native bridge kind lost: %v %v", link, err)
	}
}

func testNetlinkMessage(kind, flags uint16, sequence uint32, body []byte) []byte {
	out := make([]byte, align4(16+len(body)))
	binary.NativeEndian.PutUint32(out, uint32(16+len(body)))
	binary.NativeEndian.PutUint16(out[4:], kind)
	binary.NativeEndian.PutUint16(out[6:], flags)
	binary.NativeEndian.PutUint32(out[8:], sequence)
	copy(out[16:], body)
	return out
}

func TestNetlinkMultipartAndErrors(t *testing.T) {
	t.Parallel()
	message := testNetlinkMessage(rtmNewLink, 2, 7, testLinkPayload())
	message = append(message, testNetlinkMessage(3, 0x10, 7, nil)...)
	visited := 0
	done, interrupted, multipartErr := parseDatagram(message, 7, func(kind uint16, body []byte) error {
		visited++
		if kind != rtmNewLink {
			t.Fatalf("unexpected message kind %d", kind)
		}
		_, _, decodeErr := decodeLink(body, "net:[42]", true)
		return decodeErr
	})
	if multipartErr != nil || !done || !interrupted || visited != 1 {
		t.Fatalf(
			"multipart parser: done=%t interrupted=%t count=%d error=%v",
			done, interrupted, visited, multipartErr,
		)
	}
	// Netlink carries a negative errno as a 32-bit two's-complement value.
	permissionDenied := testU32(^uint32(unix.EACCES - 1))
	for _, kind := range []uint16{2, 3} {
		_, _, err := parseDatagram(
			testNetlinkMessage(kind, 0, 7, permissionDenied),
			7,
			func(uint16, []byte) error { return nil },
		)
		if !errors.Is(err, unix.EACCES) {
			t.Fatalf("native errno lost: %v", err)
		}
	}
	for _, data := range [][]byte{
		{1}, testNetlinkMessage(3, 0, 8, nil), testNetlinkMessage(2, 0, 7, nil),
		testNetlinkMessage(3, 0, 7, []byte{0}), testNetlinkMessage(2, 0, 7, testU32(1)),
	} {
		if _, _, err := parseDatagram(data, 7, func(uint16, []byte) error { return nil }); err == nil {
			t.Fatalf("malformed netlink envelope accepted: %x", data)
		}
	}
	if _, _, err := parseDatagram(
		testNetlinkMessage(4, 0, 7, nil),
		7,
		func(uint16, []byte) error { return nil },
	); !errors.Is(
		err,
		unix.ENOBUFS,
	) {
		t.Fatalf("overrun not reported: %v", err)
	}
}

func TestNativeErrorClassification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		code v1.Code
	}{
		{context.Canceled, v1.Code_CANCELLED}, {context.DeadlineExceeded, v1.Code_DEADLINE_EXCEEDED},
		{unix.EACCES, v1.Code_PERMISSION_DENIED}, {unix.EPERM, v1.Code_PERMISSION_DENIED},
		{unix.EPROTONOSUPPORT, v1.Code_UNSUPPORTED}, {unix.ENOMEM, v1.Code_RESOURCE_EXHAUSTED},
		{unix.EMFILE, v1.Code_RESOURCE_EXHAUSTED}, {errRecordLimit, v1.Code_RESOURCE_EXHAUSTED},
		{errByteLimit, v1.Code_RESOURCE_EXHAUSTED}, {unix.ENOBUFS, v1.Code_DATA_GAP},
		{errDumpInterrupted, v1.Code_DATA_GAP}, {errTruncated, v1.Code_DATA_GAP},
		{unix.ESRCH, v1.Code_RESOURCE_GONE}, {errMalformed, v1.Code_INTERNAL},
	}
	for _, test := range cases {
		assertNetworkCode(t, nativeError(test.err, "test native operation"), test.code)
	}
}

func assertNetworkCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func TestNetlinkBudgetsBeforeSyscalls(t *testing.T) {
	t.Parallel()
	for _, budget := range []string{"messages", "bytes"} {
		session := &netlinkSession{ctx: t.Context(), fd: -1}
		if budget == "messages" {
			session.messages = maxRecords
		} else {
			session.bytes = maxNativeBytes
		}
		err := session.dump(rtmGetLink, nil, func(uint16, []byte) error { return nil })
		if !errors.Is(err, errRecordLimit) && !errors.Is(err, errByteLimit) || session.fd != -1 {
			t.Fatalf("budget allowed a native socket: %v fd=%d", err, session.fd)
		}
	}
}

func FuzzNetlinkEnvelopes(f *testing.F) {
	f.Add(testNetlinkMessage(rtmNewLink, 2, 7, testLinkPayload()))
	f.Add(testNetlinkMessage(3, 0, 7, nil))
	f.Add([]byte{0, 0, 0, 0})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _, _ = parseDatagram(data, 7, func(uint16, []byte) error { return nil })
	})
}

func BenchmarkNetlinkEnvelope(b *testing.B) {
	data := testNetlinkMessage(sockDiagByFamily, 2, 7, testSocketPayload(familyIPv6))
	data = append(data, testNetlinkMessage(3, 0, 7, nil)...)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := parseDatagram(data, 7, func(uint16, []byte) error { return nil }); err != nil {
			b.Fatal(err)
		}
	}
}

func TestNetworkEnumerationSeparatesDumpFailuresFromFieldCaveats(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "complete"},
		{name: "interrupted", err: errDumpInterrupted},
		{name: "truncated", err: errTruncated},
		{name: "message limit", err: errRecordLimit},
		{name: "byte limit", err: errByteLimit},
		{name: "family unavailable", err: unix.EPROTONOSUPPORT},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			c := &collection{metadata: &v1.Metadata{}}
			c.issues.add("optional native field unavailable")
			if err := c.result("first requested dump", nil); err != nil {
				t.Fatal(err)
			}
			if err := c.result("second requested dump", test.err); err != nil {
				t.Fatal(err)
			}
			batch := (&probe{kind: kindSockets}).snapshot(c, nil, 0)
			if !batch.GetMetadata().GetPartial() ||
				batch.GetMetadata().GetEnumerationComplete() != (test.err == nil) {
				t.Fatalf("field caveat confused native membership: %v", batch.GetMetadata())
			}
		})
	}
}

func TestSocketOwnershipUncertaintyOnlyBlocksUndecidablePIDMembership(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		pid       uint32
		owner     uint32
		complete  bool
		confirmed bool
		wantProof bool
		wantRows  int
	}{
		{name: "unfiltered partial owners", confirmed: true, wantProof: true, wantRows: 1},
		{name: "unfiltered unvalidated owners", wantProof: true, wantRows: 1},
		{name: "selected unknown owners", pid: 100, confirmed: true},
		{name: "selected unvalidated owners", pid: 100, owner: 100, complete: true},
		{name: "selected known partial owner", pid: 100, owner: 100, confirmed: true, wantProof: true, wantRows: 1},
		{name: "selected complete nonowner", pid: 100, owner: 200, complete: true, confirmed: true, wantProof: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			c := &collection{metadata: &v1.Metadata{}, successful: 4}
			owners := ownershipResult{complete: test.complete, owners: make(map[uint64][]*v1.ProcessRef)}
			if !owners.complete {
				owners.issues.add("some procfs owners were inaccessible")
			}
			if test.owner != 0 {
				owners.owners[99] = []*v1.ProcessRef{{Pid: test.owner}}
			}
			c.issues.merge(owners.issues)
			confirmed := make(map[uint64]uint64)
			if test.confirmed {
				confirmed[10] = 99
			}
			socket := &v1.Socket{Namespace: "net:[42]", Cookie: 10, Inode: 99}
			records := c.socketRecords(&networkFilter{pid: test.pid}, []*v1.Socket{socket}, owners, confirmed)
			batch := (&probe{kind: kindSockets}).snapshot(c, records, 0)
			if len(records) != test.wantRows || batch.GetMetadata().GetEnumerationComplete() != test.wantProof {
				t.Fatalf("owner uncertainty changed socket membership incorrectly: %v", batch)
			}
		})
	}
}
