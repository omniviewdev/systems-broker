//nolint:testpackage // Private filter normalization and matching require deterministic native-record fixtures.
package linuxnetwork

import (
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestSocketFilters(t *testing.T) {
	t.Parallel()
	socket := &v1.Socket{
		Protocol: "tcp", Family: "ipv4", Namespace: "net:[42]",
		LocalAddress: "192.0.2.1", LocalPort: 443,
		RemoteAddress: "198.51.100.2", RemotePort: 50000,
		State: "ESTABLISHED", Owners: []*v1.ProcessRef{{Pid: 100}, {Pid: 200}},
	}
	cases := []struct {
		name   string
		filter *v1.Filter
		match  bool
	}{
		{"all", nil, true},
		{
			"combined",
			&v1.Filter{
				Pid:       200,
				Port:      443,
				Protocol:  "TCP4",
				Address:   "192.0.2.0/24",
				State:     "established",
				Namespace: "net:[42]",
			},
			true,
		},
		{"all owners", &v1.Filter{Pid: 100}, true},
		{"unknown owner", &v1.Filter{Pid: 300}, false},
		{"remote port", &v1.Filter{Port: 50000}, true},
		{"wrong port", &v1.Filter{Port: 80}, false},
		{"protocol", &v1.Filter{Protocol: "udp"}, false},
		{"family", &v1.Filter{Protocol: "tcp6"}, false},
		{"local address", &v1.Filter{Address: "192.0.2.1"}, true},
		{"remote address", &v1.Filter{Address: "198.51.100.2"}, true},
		{"remote prefix", &v1.Filter{Address: "198.51.100.0/24"}, true},
		{"wrong address", &v1.Filter{Address: "203.0.113.1"}, false},
		{"wrong state", &v1.Filter{State: "LISTEN"}, false},
		{"wrong namespace", &v1.Filter{Namespace: "net:[43]"}, false},
		{"mapped IPv4", &v1.Filter{Address: "::ffff:192.0.2.1"}, true},
		{"mapped IPv4 prefix", &v1.Filter{Address: "::ffff:192.0.2.0/120"}, true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			filter, err := compileFilter("sockets", test.filter)
			if err != nil {
				t.Fatal(err)
			}
			if actual := filter.matchesSocket(socket); actual != test.match {
				t.Fatalf("match = %t, want %t", actual, test.match)
			}
		})
	}
}

func TestNeighborFilterNormalizesState(t *testing.T) {
	t.Parallel()
	filter, err := compileFilter("neighbors", &v1.Filter{State: "reachable"})
	if err != nil || filter.state != "REACHABLE" {
		t.Fatalf("neighbor state normalization: %+v %v", filter, err)
	}
}

func TestRouteAndInterfaceAddressFilters(t *testing.T) {
	t.Parallel()
	route := &v1.Route{Destination: "192.0.2.0/24", Gateway: "203.0.113.1"}
	for _, address := range []string{"192.0.2.77", "192.0.2.0/25", "192.0.0.0/16", "203.0.113.1"} {
		filter, err := compileFilter("routes", &v1.Filter{Address: address})
		if err != nil || !filter.matchesRoute(route) {
			t.Fatalf("route did not match %s: %v", address, err)
		}
	}
	filter, err := compileFilter("routes", &v1.Filter{Address: "198.51.100.1"})
	if err != nil || filter.matchesRoute(route) {
		t.Fatalf("unrelated route matched: %v", err)
	}
	filter, err = compileFilter("interfaces", &v1.Filter{Address: "192.0.2.77"})
	if err != nil || !filter.matchesAddress("192.0.2.77/24") || filter.matchesAddress("192.0.2.78/24") {
		t.Fatalf("interface filter must match assigned address, not its whole subnet: %v", err)
	}
}

func FuzzNetworkFilters(f *testing.F) {
	f.Add("tcp", "192.0.2.1", "LISTEN", "net:[42]", uint32(443), uint32(100))
	f.Add("udp6", "2001:db8::/32", "UNCONN", "net:[43]", uint32(53), uint32(0))
	f.Fuzz(func(_ *testing.T, protocol, address, state, namespace string, port, pid uint32) {
		filter, err := compileFilter(
			"sockets",
			&v1.Filter{Protocol: protocol, Address: address, State: state, Namespace: namespace, Port: port, Pid: pid},
		)
		if err == nil {
			_ = filter.matchesSocket(
				&v1.Socket{
					Protocol:      "tcp",
					Family:        "ipv4",
					LocalAddress:  "192.0.2.1",
					RemoteAddress: "198.51.100.2",
					Namespace:     "net:[42]",
				},
			)
		}
	})
}

func BenchmarkSocketFilter(b *testing.B) {
	filter, err := compileFilter(
		"sockets",
		&v1.Filter{
			Pid:       200,
			Port:      443,
			Protocol:  "tcp",
			Address:   "192.0.2.0/24",
			State:     "ESTABLISHED",
			Namespace: "net:[42]",
		},
	)
	if err != nil {
		b.Fatal(err)
	}
	socket := &v1.Socket{
		Protocol:      "tcp",
		Family:        "ipv4",
		LocalAddress:  "192.0.2.1",
		RemoteAddress: "198.51.100.2",
		LocalPort:     443,
		State:         "ESTABLISHED",
		Namespace:     "net:[42]",
		Owners:        []*v1.ProcessRef{{Pid: 100}, {Pid: 200}},
	}
	b.ReportAllocs()
	for b.Loop() {
		if !filter.matchesSocket(socket) {
			b.Fatal("expected socket match")
		}
	}
}
