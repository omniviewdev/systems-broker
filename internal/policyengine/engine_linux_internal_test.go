//go:build linux

package policyengine

import (
	"net"
	"sync"
	"testing"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type testRegistry struct {
	mu     sync.Mutex
	probes map[string]extension.Probe
}

func (r *testRegistry) AddProbes(probes []extension.Probe) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, probe := range probes {
		r.probes[probe.Descriptor().GetId()] = probe
	}
	return nil
}

func (r *testRegistry) RemoveProbes(ids []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range ids {
		delete(r.probes, id)
	}
}

func (r *testRegistry) probe(id string) extension.Probe {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.probes[id]
}

// TestSocketRateIsSharedAcrossPolicies loads two policies that ask one
// socket the same question. Within the minimum interval the socket is asked
// once, for answers and for failures alike, and closing the engine returns
// every cached byte to the budget.
func TestSocketRateIsSharedAcrossPolicies(t *testing.T) {
	t.Parallel()
	for name, serve := range map[string]func(conn net.Conn){
		"answer":  reply(`{"version":"21.2.2"}`),
		"failure": reply("ERROR: busy"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			server := startCeph(t, dir+"/ceph-osd.0.asok", serve)
			registry := &testRegistry{probes: map[string]extension.Probe{}}
			engine, err := New(t.Context(), &Options{
				Registry: registry,
				Grants: &pb.CollectionGrants{Sources: []*pb.SourceGrant{
					{
						Kind:      pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET,
						PathGlobs: []string{dir + "/ceph-osd.{osd:uint}.asok"},
						Owners: []string{
							currentUser(t).Username,
						},
						DataClasses: []pb.DataClass{pb.DataClass_DATA_CLASS_READ},
					},
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, policyName := range []string{"first", "second"} {
				batch := loadAndCollect(t, engine, registry, policyName, dir)
				if name == "answer" && len(batch.GetRecords()) != 1 {
					t.Fatalf("%s records = %v", policyName, batch)
				}
			}
			if requests := server.requests.Load(); requests != 1 {
				t.Fatalf("the socket was asked %d times within its minimum interval", requests)
			}
			engine.Close()
			if used := engine.memory.InUse(); used != 0 {
				t.Fatalf("%d bytes still charged after Close", used)
			}
		})
	}
}

func loadAndCollect(t *testing.T, engine *Engine, registry *testRegistry, name, dir string) *v1.Batch {
	t.Helper()
	result, _, err := engine.Handle(t.Context(), &pb.CollectionPolicyRequest{
		Action: &pb.CollectionPolicyRequest_Load{Load: compileSocketPolicy(t, name, dir).Document()},
	})
	if err != nil || result.GetHandle() == "" {
		t.Fatalf("load %s: %v %v", name, result, err)
	}
	batch, err := registry.probe("policy."+name+".version").
		Collect(t.Context(), &v1.Request{Operation: v1.Operation_LIST})
	if err != nil {
		t.Fatal(err)
	}
	return batch
}
