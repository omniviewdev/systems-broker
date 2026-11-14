package linuxnetwork_test

import (
	"errors"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxnetwork"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestProbeDescriptorsAndIsolation(t *testing.T) {
	t.Parallel()
	probes := linuxnetwork.New()
	if len(probes) != 4 {
		t.Fatalf("got %d probes", len(probes))
	}
	for i, id := range []string{"network.interfaces", "network.routes", "network.neighbors", "network.sockets"} {
		descriptor := probes[i].Descriptor()
		if descriptor.GetId() != id || descriptor.GetMode() != "sampled" || len(descriptor.GetOperations()) != 3 ||
			len(descriptor.GetPlatforms()) != 1 || descriptor.GetPlatforms()[0] != "linux" {
			t.Fatalf("descriptor: %v", descriptor)
		}
		descriptor.GetPlatforms()[0] = "mutated"
		if probes[i].Descriptor().GetPlatforms()[0] != "linux" {
			t.Fatal("caller mutated shared descriptor state")
		}
	}
}

func TestInvalidFiltersAreNotSilentlyIgnored(t *testing.T) {
	t.Parallel()
	p := networkProbe(t, "network.sockets")
	for _, filter := range []*v1.Filter{
		{Port: 65536}, {Protocol: "icmp"}, {Address: "not an IP"}, {Address: "192.0.2.1/33"},
		{Address: "fe80::1%eth0"}, {State: "unknown"}, {State: "ESTABLISHED|SYN_SENT"},
		{Namespace: strings.Repeat("x", 129)}, {State: strings.Repeat("x", 33)},
	} {
		_, err := p.Collect(t.Context(), &v1.Request{Filter: filter})
		assertNetworkCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
	for _, kind := range []string{"interfaces", "routes", "neighbors"} {
		p = networkProbe(t, "network."+kind)
		for _, filter := range []*v1.Filter{{Pid: 1}, {Port: 80}, {Protocol: "tcp"}} {
			_, err := p.Collect(t.Context(), &v1.Request{Filter: filter})
			assertNetworkCode(t, err, v1.Code_INVALID_ARGUMENT)
		}
	}
	for _, kind := range []string{"interfaces", "routes"} {
		p = networkProbe(t, "network."+kind)
		_, err := p.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{State: "REACHABLE"}})
		assertNetworkCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
}

func networkProbe(t testing.TB, id string) extension.Probe {
	t.Helper()
	for _, p := range linuxnetwork.New() {
		if p.Descriptor().GetId() == id {
			return p
		}
	}
	t.Fatalf("missing network probe %q", id)
	return nil
}

func assertNetworkCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}
