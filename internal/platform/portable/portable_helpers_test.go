//nolint:testpackage // Private lifetime, filter, metadata-bound, and allocation invariants require direct fixtures.
package portable

import (
	"strconv"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestProcessIdentityIncludesEveryLifetimeDimension(t *testing.T) {
	t.Parallel()
	original := &v1.ProcessRef{HostId: "host", BootId: "boot", Namespace: "native", Pid: 42, StartToken: 123456789}
	identity := processID(original)
	if identity != processID(proto.Clone(original).(*v1.ProcessRef)) {
		t.Fatal("equal process identities have different record IDs")
	}
	changes := []struct {
		name   string
		change func(*v1.ProcessRef)
	}{
		{name: "host", change: func(ref *v1.ProcessRef) { ref.HostId = "other-host" }},
		{name: "boot", change: func(ref *v1.ProcessRef) { ref.BootId = "other-boot" }},
		{name: "namespace", change: func(ref *v1.ProcessRef) { ref.Namespace = "other-native-namespace" }},
		{name: "pid", change: func(ref *v1.ProcessRef) { ref.Pid++ }},
		{name: "creation", change: func(ref *v1.ProcessRef) { ref.StartToken++ }},
	}
	for _, test := range changes {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ref := proto.Clone(original).(*v1.ProcessRef)
			test.change(ref)
			if identity == processID(ref) {
				t.Fatal("identity dimension did not change record ID")
			}
		})
	}
}

func TestResourceIdentitySeparatesComponents(t *testing.T) {
	t.Parallel()
	if resourceID("test", "a/b", "c") == resourceID("test", "a", "b/c") {
		t.Fatal("identity separators caused a collision")
	}
}

func TestParentReferenceRejectsReusedParentPID(t *testing.T) {
	t.Parallel()
	identity := nativeIdentity{host: "h", boot: "b", namespace: "n"}
	child := &v1.Process{Ref: processRef(identity, 2, 100), ParentPid: 1}
	newParent := &v1.Process{Ref: processRef(identity, 1, 200)}
	attachParents([]*v1.Record{processRecord(child), processRecord(newParent)})
	if child.GetParent() != nil {
		t.Fatal("newly reused parent PID became an older child's parent")
	}
	oldParent := &v1.Process{Ref: processRef(identity, 1, 50)}
	attachParents([]*v1.Record{processRecord(child), processRecord(oldParent)})
	if !proto.Equal(child.GetParent(), oldParent.GetRef()) {
		t.Fatal("known older parent identity was not attached")
	}
}

func TestSocketFiltersPreserveKnownOwners(t *testing.T) {
	t.Parallel()
	identity := nativeIdentity{host: "h", boot: "b", namespace: "n"}
	socket := &v1.Socket{
		Protocol: "tcp", Family: "ipv4", LocalAddress: "127.0.0.1", LocalPort: 443,
		RemoteAddress: "127.0.0.2", RemotePort: 50000, State: "ESTABLISHED",
		Owners: []*v1.ProcessRef{processRef(identity, 12, 44), processRef(identity, 4, 33)},
	}
	record := socketRecord(identity, socket, "native-cookie")
	if socket.GetOwners()[0].GetPid() != 4 || socket.GetOwnershipComplete() {
		t.Fatal("owners were not ordered or incomplete ownership was overstated")
	}
	if !matches(
		record,
		&v1.Filter{Pid: 12, Port: 443, Protocol: "TCP", State: "established", Address: "127.0.0.2", Namespace: "n"},
		"n",
	) {
		t.Fatal("matching socket was filtered")
	}
	filters := []*v1.Filter{
		{Pid: 99}, {Port: 1}, {Protocol: "udp"}, {Address: "10.0.0.1"}, {State: "LISTEN"}, {Namespace: "other"},
	}
	for _, filter := range filters {
		if matches(record, filter, "n") {
			t.Fatalf("nonmatching socket passed filter: %v", filter)
		}
	}
}

func TestPortableLazyFieldSelection(t *testing.T) {
	t.Parallel()
	if wants(&v1.Request{}, "arguments") || wants(&v1.Request{}, "executable") {
		t.Fatal("sensitive enrichment enabled by default")
	}
	if !wants(&v1.Request{Fields: []string{"arguments"}}, "arguments") {
		t.Fatal("explicit arguments selection ignored")
	}
	if !wants(&v1.Request{Fields: []string{"process.executable"}}, "executable") {
		t.Fatal("qualified executable selection ignored")
	}
}

func TestPortableLimitationsAreBoundedAndReportOverflow(t *testing.T) {
	t.Parallel()
	const (
		metadataLimit    = 32
		extraLimitations = 8
	)
	var notes limitations
	for index := range metadataLimit + extraLimitations {
		notes.add("limitation " + strconv.Itoa(index))
	}
	if len(notes.values) != metadataLimit {
		t.Fatalf("unbounded metadata: %d limitations", len(notes.values))
	}
	if notes.values[metadataLimit-1] != "additional native limitation details omitted by the metadata bound" {
		t.Fatal("metadata overflow went unreported")
	}
	before := len(notes.values)
	notes.add(notes.values[0])
	if len(notes.values) != before {
		t.Fatal("duplicate limitation consumed metadata space")
	}
}

func TestProcessEnrichmentBudgetCountsEmptyArgumentSlots(t *testing.T) {
	t.Parallel()
	const (
		argumentSlots   = 2048
		stringSlotBytes = 16
	)
	entry := &v1.Process{Arguments: make([]string, argumentSlots)}
	if size := processEnrichmentBytes(entry); size < argumentSlots*stringSlotBytes {
		t.Fatalf("empty argument allocation escaped memory accounting: %d", size)
	}
}

func TestNativeCapabilityPreservesPermissionAndBounds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		code v1.Code
		want v1.CapabilityStatus
	}{
		{v1.Code_PERMISSION_DENIED, v1.CapabilityStatus_CAP_PERMISSION_DENIED},
		{v1.Code_UNSUPPORTED, v1.CapabilityStatus_UNSUPPORTED_KERNEL},
		{v1.Code_RESOURCE_EXHAUSTED, v1.CapabilityStatus_RESOURCE_LIMIT},
	} {
		t.Run(test.code.String(), func(t *testing.T) {
			t.Parallel()
			if got := capabilityErrorStatus(extension.Status(test.code, "native failure")); got != test.want {
				t.Fatalf("status %v: got %v, want %v", test.code, got, test.want)
			}
		})
	}
}

func TestNativeMetadataSeparatesEnumerationFromFieldVisibility(t *testing.T) {
	t.Parallel()
	complete, incomplete := true, false
	for _, test := range []struct {
		name       string
		complete   *bool
		limitation string
	}{
		{name: "unknown"},
		{name: "unknown with field caveat", limitation: "native CPU fields unavailable"},
		{name: "complete", complete: &complete},
		{name: "complete with field caveat", complete: &complete, limitation: "native CPU fields unavailable"},
		{name: "incomplete", complete: &incomplete, limitation: "native process identity unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const observedUnixNano = 123456789
			identity := nativeIdentity{host: "h", boot: "b", namespace: "n"}
			notes := limitations{enumerationComplete: test.complete}
			if test.limitation != "" {
				notes.add(test.limitation)
			}
			metadata := notes.metadata(identity, "native-fixture", observedUnixNano)
			if metadata.GetHostId() != identity.host || metadata.GetBootId() != identity.boot ||
				metadata.GetNamespace() != identity.namespace || metadata.GetSource() != "native-fixture" ||
				metadata.GetObservedUnixNano() != observedUnixNano {
				t.Fatalf("native metadata identity changed: %v", metadata)
			}
			if metadata.GetPartial() != (test.limitation != "") {
				t.Fatalf("field visibility caveat lost: %v", metadata)
			}
			assertNativeEnumerationComplete(t, metadata, test.complete)
		})
	}
}

func assertNativeEnumerationComplete(t *testing.T, metadata *v1.Metadata, want *bool) {
	t.Helper()
	if want == nil {
		if metadata.EnumerationComplete != nil {
			t.Fatal("unknown enumeration completeness became a claim")
		}
		return
	}
	if metadata.EnumerationComplete == nil || metadata.GetEnumerationComplete() != *want {
		t.Fatalf("enumeration completeness changed with field caveats: %v", metadata)
	}
}
