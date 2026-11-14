package portable_test

import (
	"bytes"
	"context"
	"net"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/portable"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	nativeCollectionTimeout = 10 * time.Second
	nativeSentinelKey       = "BROKER_NATIVE_ENV_SENTINEL"
	nativeSentinelValue     = "private-value-not-for-telemetry-7ffbe186"
	nativeLoopbackAddress   = "127.0.0.1"
)

func requireNativeConformance(t *testing.T) {
	t.Helper()
	if os.Getenv("BROKER_NATIVE_CONFORMANCE") != "1" {
		t.Skip("set BROKER_NATIVE_CONFORMANCE=1 on the actual native host")
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("portable native conformance requires a Darwin or Windows runtime")
	}
}

func nativeTestCollect(t *testing.T, collector extension.Probe, request *v1.Request) *v1.Batch {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), nativeCollectionTimeout)
	defer cancel()
	batch, err := collector.Collect(ctx, request)
	if err != nil {
		t.Fatalf("%s: %v", collector.Descriptor().GetId(), err)
	}
	metadata := batch.GetMetadata()
	if metadata.GetHostId() == "" || metadata.GetBootId() == "" || metadata.GetSource() == "" {
		t.Fatalf("missing native identity metadata: %v", metadata)
	}
	if batch.GetCollectionStartUnixNano() <= 0 ||
		batch.GetCollectionEndUnixNano() < batch.GetCollectionStartUnixNano() {
		t.Fatal("invalid native collection interval")
	}
	if metadata.GetPartial() && len(metadata.GetLimitations()) == 0 {
		t.Fatal("partial native visibility lacks an explanation")
	}
	return batch
}

func findNativeSelf(t *testing.T, batch *v1.Batch) *v1.Process {
	t.Helper()
	for _, record := range batch.GetRecords() {
		entry := record.GetProcess()
		if entry != nil && entry.GetRef().GetPid() == uint32(os.Getpid()) {
			return entry
		}
	}
	t.Fatal("native process snapshot omitted its own process")
	return nil
}

func TestNativeProcessConformance(t *testing.T) {
	requireNativeConformance(t)
	t.Setenv(nativeSentinelKey, nativeSentinelValue)
	collector := portable.Processes()
	base := nativeTestCollect(t, collector, &v1.Request{})
	self := findNativeSelf(t, base)
	assertNativeProcessSnapshot(t, base, self)
	frozen := proto.Clone(base)
	lazy := nativeTestCollect(
		t,
		collector,
		&v1.Request{Fields: []string{"executable", "arguments"}, Filter: &v1.Filter{Pid: uint32(os.Getpid())}},
	)
	assertNativeProcessEnrichment(t, self, findNativeSelf(t, lazy))
	if !proto.Equal(base, frozen) {
		t.Fatal("later native collection mutated an earlier immutable snapshot")
	}
	encoded, err := protojson.Marshal(lazy)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encoded, []byte(nativeSentinelValue)) {
		t.Fatal("native environment appeared in telemetry")
	}
}

func assertNativeProcessSnapshot(t *testing.T, batch *v1.Batch, self *v1.Process) {
	t.Helper()
	ref, metadata := self.GetRef(), batch.GetMetadata()
	if ref.GetStartToken() == 0 || ref.GetHostId() != metadata.GetHostId() ||
		ref.GetBootId() != metadata.GetBootId() || ref.GetNamespace() != metadata.GetNamespace() {
		t.Fatalf("invalid native creation reference: %v", ref)
	}
	if self.CpuUserNs == nil || self.CpuSystemNs == nil || self.RssBytes == nil ||
		self.VirtualBytes == nil || self.Threads == nil {
		t.Fatalf("native self metric availability missing: %v", self)
	}
	if self.GetName() == "" || self.GetRssBytes() == 0 || self.GetVirtualBytes() == 0 || self.GetThreads() == 0 {
		t.Fatalf("native self metrics missing: %v", self)
	}
	if self.Executable != nil || len(self.GetArguments()) != 0 {
		t.Fatal("native snapshot eagerly collected lazy process fields")
	}
	switch runtime.GOOS {
	case "windows":
		if !strings.HasPrefix(self.GetUserId(), "S-1-") || !strings.HasPrefix(self.GetGroupId(), "S-1-") {
			t.Fatalf("Windows native token identity is not SID-based: %q/%q", self.GetUserId(), self.GetGroupId())
		}
	case "darwin":
		if self.GetUserId() != strconv.Itoa(os.Geteuid()) || self.GetGroupId() != strconv.Itoa(os.Getegid()) {
			t.Fatalf("native effective identity mismatch: %q/%q", self.GetUserId(), self.GetGroupId())
		}
	}
}

func assertNativeProcessEnrichment(t *testing.T, self, enriched *v1.Process) {
	t.Helper()
	if !proto.Equal(self.GetRef(), enriched.GetRef()) {
		t.Fatal("native creation identity changed for a still-running process")
	}
	if enriched.GetExecutable() == "" {
		t.Fatal("native executable enrichment missing")
	}
	wantPath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wantFile, wantErr := os.Stat(wantPath)
	gotFile, gotErr := os.Stat(enriched.GetExecutable())
	if wantErr != nil || gotErr != nil || !os.SameFile(wantFile, gotFile) {
		t.Fatalf("native executable mismatch: got %q, want %q", enriched.GetExecutable(), wantPath)
	}
	if !reflect.DeepEqual(enriched.GetArguments(), os.Args) {
		t.Fatalf("native arguments mismatch: got %q, want %q", enriched.GetArguments(), os.Args)
	}
	if enriched.CpuUserNs == nil || enriched.CpuSystemNs == nil {
		t.Fatalf("enriched native CPU availability missing: %v", enriched)
	}
	if enriched.GetCpuUserNs() < self.GetCpuUserNs() || enriched.GetCpuSystemNs() < self.GetCpuSystemNs() {
		t.Fatal("native cumulative CPU counters decreased")
	}
}

func nativeNetworkProbe(t *testing.T, id string) extension.Probe {
	t.Helper()
	for _, collector := range portable.Network() {
		if collector.Descriptor().GetId() == id {
			return collector
		}
	}
	t.Fatalf("native network probe %q missing", id)
	return nil
}

func TestNativeInterfaceConformance(t *testing.T) {
	t.Parallel()
	requireNativeConformance(t)
	interfaces := nativeTestCollect(t, nativeNetworkProbe(t, "network.interfaces"), &v1.Request{})
	if len(interfaces.GetRecords()) == 0 {
		t.Fatal("native interface table is empty")
	}
	for _, record := range interfaces.GetRecords() {
		entry := record.GetInterface()
		if entry == nil {
			t.Fatal("interface probe returned a different record type")
		}
		native, err := net.InterfaceByIndex(int(entry.GetIndex()))
		if err != nil {
			t.Fatal(err)
		}
		if native.Name != entry.GetName() || uint32(max(native.MTU, 0)) != entry.GetMtu() {
			t.Fatalf("native interface mapping mismatch: %v / %v", native, entry)
		}
		if native.MTU < 0 && !interfaces.GetMetadata().GetPartial() {
			t.Fatal("unavailable native MTU must retain partial visibility")
		}
		if entry.GetNamespace() != interfaces.GetMetadata().GetNamespace() {
			t.Fatal("native interface namespace mismatch")
		}
	}
}

func TestNativeSocketConformance(t *testing.T) {
	t.Parallel()
	requireNativeConformance(t)
	tcpPort, udpPort := openNativeConformanceSockets(t)
	processes := nativeTestCollect(
		t,
		portable.Processes(),
		&v1.Request{Filter: &v1.Filter{Pid: uint32(os.Getpid())}},
	)
	self := findNativeSelf(t, processes)
	sockets := nativeTestCollect(t, nativeNetworkProbe(t, "network.sockets"), &v1.Request{})
	assertNativeSocketRecords(t, sockets, self.GetRef(), tcpPort, udpPort)
}

func openNativeConformanceSockets(t *testing.T) (uint32, uint32) {
	t.Helper()
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "tcp4", net.JoinHostPort(nativeLoopbackAddress, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	packet, err := config.ListenPacket(t.Context(), "udp4", net.JoinHostPort(nativeLoopbackAddress, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = packet.Close() })
	tcpAddress, tcpOK := listener.Addr().(*net.TCPAddr)
	udpAddress, udpOK := packet.LocalAddr().(*net.UDPAddr)
	if !tcpOK || !udpOK {
		t.Fatal("native listeners returned unexpected address types")
	}
	return uint32(tcpAddress.Port), uint32(udpAddress.Port)
}

func assertNativeSocketRecords(t *testing.T, batch *v1.Batch, self *v1.ProcessRef, tcpPort, udpPort uint32) {
	t.Helper()
	foundTCP, foundUDP := false, false
	for _, record := range batch.GetRecords() {
		entry := record.GetSocket()
		if entry == nil {
			t.Fatal("socket probe returned a different record type")
		}
		if entry.GetOwnershipComplete() {
			t.Fatal("portable native API falsely claimed all-owner coverage")
		}
		if entry.GetLocalAddress() != nativeLoopbackAddress {
			continue
		}
		switch {
		case entry.GetProtocol() == "tcp" && entry.GetLocalPort() == tcpPort:
			if entry.GetState() != "LISTEN" {
				t.Fatalf("native listener state is %q", entry.GetState())
			}
			foundTCP = true
		case entry.GetProtocol() == "udp" && entry.GetLocalPort() == udpPort:
			foundUDP = true
		default:
			continue
		}
		assertNativeSocketOwner(t, entry, self)
	}
	if !foundTCP || !foundUDP {
		t.Fatalf("native socket enumeration: TCP=%v UDP=%v", foundTCP, foundUDP)
	}
}

func assertNativeSocketOwner(t *testing.T, entry *v1.Socket, self *v1.ProcessRef) {
	t.Helper()
	for _, owner := range entry.GetOwners() {
		if proto.Equal(owner, self) {
			return
		}
	}
	t.Fatalf("native socket lacks correct stable process owner: %v", entry)
}

func TestNativeRouteAndNeighborConformance(t *testing.T) {
	t.Parallel()
	requireNativeConformance(t)
	for _, id := range []string{"network.routes", "network.neighbors"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			collector := nativeNetworkProbe(t, id)
			capability := collector.Capability(t.Context())
			if capability.GetStatus() == v1.CapabilityStatus_UNSUPPORTED_KERNEL ||
				capability.GetStatus() == v1.CapabilityStatus_UNSUPPORTED_OS {
				t.Skipf("native API unavailable: %s", capability.GetReason())
			}
			batch := nativeTestCollect(t, collector, &v1.Request{})
			assertNativeNetworkIDs(t, batch)
			for _, record := range batch.GetRecords() {
				assertNativeRouteOrNeighbor(t, record)
			}
		})
	}
}

func assertNativeNetworkIDs(t *testing.T, batch *v1.Batch) {
	t.Helper()
	ids := make(map[string]struct{}, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		id := record.GetId()
		if id == "" {
			t.Fatal("native network record lacks identity")
		}
		if _, duplicate := ids[id]; duplicate {
			t.Fatalf("duplicate native network identity: %s", id)
		}
		ids[id] = struct{}{}
	}
}

func assertNativeRouteOrNeighbor(t *testing.T, record *v1.Record) {
	t.Helper()
	if route := record.GetRoute(); route != nil {
		if _, _, err := net.ParseCIDR(route.GetDestination()); err != nil {
			t.Fatalf("invalid native route prefix: %q", route.GetDestination())
		}
		return
	}
	neighbor := record.GetNeighbor()
	if neighbor == nil {
		t.Fatal("native route/neighbor probe returned a different record type")
	}
	if neighbor.GetAddress() == "" || neighbor.GetInterfaceIndex() == 0 {
		t.Fatalf("invalid native neighbor: %v", neighbor)
	}
}
