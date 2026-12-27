//go:build linux

package policyengine

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

const examplePolicy = "../../examples/policies/ceph-osd/"

// fakeOSD answers admin socket requests from the example's fixtures and
// counts them per minute of fake time.
type fakeOSD struct {
	clock *fakeClock
	start time.Time

	mu        sync.Mutex
	perMinute map[int]int
	times     []time.Time
}

func (f *fakeOSD) serve(t *testing.T, listener net.Listener) {
	t.Helper()
	files := map[string]string{
		"version": "version.json", "status": "status.json", "perf dump": "perf.json", "perf schema": "schema.json",
		"dump_historic_ops": "ops.json", "config diff": "config.json",
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			raw, readErr := bufio.NewReader(conn).ReadBytes(0)
			if readErr != nil || len(raw) < 2 {
				return
			}
			var request struct {
				Prefix string `json:"prefix"`
			}
			if json.Unmarshal(raw[:len(raw)-1], &request) != nil {
				return
			}
			f.mu.Lock()
			f.perMinute[int(f.clock.Now().Sub(f.start)/time.Minute)]++
			f.times = append(f.times, f.clock.Now())
			f.mu.Unlock()
			body := []byte("{}")
			if file, ok := files[request.Prefix]; ok && !strings.Contains(string(raw), `"logger"`) {
				var fixtureErr error
				if body, fixtureErr = os.ReadFile(examplePolicy + "fixtures/osd.0/" + file); fixtureErr != nil {
					return
				}
			}
			var prefix [4]byte
			binary.BigEndian.PutUint32(prefix[:], uint32(len(body)))
			_, _ = conn.Write(append(prefix[:], body...))
		}()
	}
}

func hostilePolicy(t *testing.T, dir string) *pb.CollectionPolicy {
	return namedHostile(t, dir, "hostile")
}

func namedHostile(t *testing.T, dir, name string) *pb.CollectionPolicy {
	t.Helper()
	var requests, fields strings.Builder
	for index := range 15 {
		fmt.Fprintf(
			&requests,
			"    - {name: v%d, source: osd, command: perf dump, args: {logger: l%d}}\n",
			index,
			index,
		)
		fmt.Fprintf(
			&fields,
			"        - {name: f%d, id: %d, type: string, max_length: 8, from: {request: v%d, path: .version}}\n",
			index,
			index+2,
			index,
		)
	}
	document, _, err := yamlload.Policy("hostile.yaml", []byte(`apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: `+name+`, version: 1.0.0}
spec:
  platforms: [linux]
  interval: {default: 5s, min: 5s}
  sources:
    - name: osd
      kind: ceph_admin_socket
      instances: [{glob: '`+dir+`/{cluster:name}-osd.{osd:uint}.asok'}]
      owners: [`+currentUser(t).Username+`]
      data_class: [read]
  requests:
`+requests.String()+`  records:
    - type: Hostile
      foreach: {request: v0, path: .}
      identity: [osd]
      fields:
        - {name: osd, id: 1, type: uint64, from: {label: osd}}
`+fields.String()))
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func exampleDocument(t *testing.T, dir string) *pb.CollectionPolicy {
	t.Helper()
	text, err := os.ReadFile(examplePolicy + "policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	replaced := strings.NewReplacer(
		"/var/run/ceph/", dir+"/",
		`owners: [root, ceph, "uid:167"]`, "owners: ["+currentUser(t).Username+"]",
	).Replace(string(text))
	if replaced == string(text) {
		t.Fatal("the example no longer has the globs and owners this test rewrites")
	}
	document, _, err := yamlload.Policy("ceph-osd.yaml", []byte(replaced))
	if err != nil {
		t.Fatal(err)
	}
	return document
}

// TestHostilePolicyDoesNotStarveTheExample runs a policy with 15 variants of
// one command beside the Ceph example against one fake OSD socket for ten
// minutes of fake time. Every record type of the example gets records in
// every cycle, the hostile policy is told that the command budget is spent,
// and the socket sees about the budget, not more.
func TestHostilePolicyDoesNotStarveTheExample(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	listener, err := net.Listen("unix", filepath.Join(dir, "ceph-osd.0.asok"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	clock := newFakeClock()
	osd := &fakeOSD{clock: clock, start: clock.Now(), perMinute: map[int]int{}}
	go osd.serve(t, listener)

	engine, registry := newBudgetEngine(t, dir)
	engine.exchanges.now = clock.Now
	loadDocument(t, engine, hostilePolicy(t, dir))
	loadDocument(t, engine, exampleDocument(t, dir))

	example, hostile := registry.probeIDs("policy.ceph-osd."), registry.probeIDs("policy.hostile.")
	if len(example) != 7 || len(hostile) != 1 {
		t.Fatalf("probes = %v, %v", example, hostile)
	}
	var budgetText string
	for cycle := range 120 { // ten minutes in steps of five seconds
		for _, text := range listLimitations(t, registry, hostile[0]) {
			if strings.Contains(text, "command_budget") {
				budgetText = text
			}
		}
		requireListed(t, registry, example, cycle)
		clock.advance(5 * time.Second)
	}
	if !strings.Contains(budgetText, "command budget") {
		t.Fatalf("the hostile policy was never told the budget is spent: %q", budgetText)
	}
	if strings.Contains(budgetText, "busy") {
		t.Fatalf("the text calls a spent budget busy: %q", budgetText)
	}
	osd.requireWithin(t, 2*policy.MaxSocketCommandsPerMinute)
}

// TestLoadAndValidateWarn reports a rate above half of the budget in the
// result of both actions, without refusing the load.
func TestLoadAndValidateWarn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	engine, _ := newBudgetEngine(t, dir)
	document := hostilePolicy(t, dir)
	validated, err := engine.Handle(t.Context(), &pb.CollectionPolicyRequest{
		Action: &pb.CollectionPolicyRequest_Validate{Validate: document},
	})
	if err != nil || len(validated.Result.GetWarnings()) != 1 ||
		validated.Result.GetWarnings()[0].GetCode() != pb.DiagnosticCode_DIAGNOSTIC_CODE_COMMAND_BUDGET {
		t.Fatalf("validate = %v, %v", validated, err)
	}
	loaded, err := engine.Handle(t.Context(), &pb.CollectionPolicyRequest{
		Action: &pb.CollectionPolicyRequest_Load{Load: document},
	})
	if err != nil || loaded.Result.GetHandle() == "" || len(loaded.Result.GetWarnings()) != 1 {
		t.Fatalf("load = %v, %v", loaded, err)
	}
}

// newBudgetEngine grants the example's sockets in dir to the current user.
func newBudgetEngine(t *testing.T, dir string) (*Engine, *testRegistry) {
	t.Helper()
	registry := &testRegistry{probes: map[string]extension.Probe{}}
	engine, err := New(t.Context(), &Options{
		Registry: registry,
		Grants: &pb.CollectionGrants{Sources: []*pb.SourceGrant{{
			Kind: pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET,
			PathGlobs: []string{
				dir + "/{cluster:name}-osd.{osd:uint}.asok", dir + "/{fsid:uuid}/ceph-osd.{osd:uint}.asok",
			},
			Owners:      []string{currentUser(t).Username},
			DataClasses: []pb.DataClass{pb.DataClass_DATA_CLASS_READ, pb.DataClass_DATA_CLASS_READ_SENSITIVE},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	return engine, registry
}

func (r *testRegistry) probeIDs(prefix string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []string
	for id := range r.probes {
		if strings.HasPrefix(id, prefix) {
			ids = append(ids, id)
		}
	}
	return ids
}

func listLimitations(t *testing.T, registry *testRegistry, id string) []string {
	t.Helper()
	batch, err := registry.probe(id).Collect(t.Context(), &v1.Request{Operation: v1.Operation_LIST})
	if err != nil {
		t.Fatal(err)
	}
	return batch.GetMetadata().GetLimitations()
}

// requireListed lists every probe and requires records without limitations.
func requireListed(t *testing.T, registry *testRegistry, ids []string, cycle int) {
	t.Helper()
	for _, id := range ids {
		batch, err := registry.probe(id).Collect(t.Context(), &v1.Request{Operation: v1.Operation_LIST})
		if err != nil {
			t.Fatal(err)
		}
		if len(batch.GetRecords()) == 0 || len(batch.GetMetadata().GetLimitations()) != 0 {
			t.Fatalf("cycle %d: %s: %d records, limitations %q", cycle, id, len(batch.GetRecords()),
				batch.GetMetadata().GetLimitations())
		}
	}
}

// requireWithin requires that no minute of fake time brought more commands.
func (f *fakeOSD) requireWithin(t *testing.T, most int) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for minute, commands := range f.perMinute {
		if commands > most {
			t.Fatalf("minute %d: the socket saw %d commands", minute, commands)
		}
	}
	t.Logf("commands per minute: %v", f.perMinute)
}

// requireSlidingCap requires at most the documented cap in every sliding minute.
func (f *fakeOSD) requireSlidingCap(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	low := 0
	for high, at := range f.times {
		for at.Sub(f.times[low]) >= time.Minute {
			low++
		}
		if high-low+1 > policy.MaxSocketCommandsPerMinute {
			t.Fatalf("%d commands in the minute before %v", high-low+1, at)
		}
	}
}

func newFakeSocket(t *testing.T) (string, *fakeOSD, *fakeClock) {
	t.Helper()
	dir := t.TempDir()
	listener, err := net.Listen("unix", filepath.Join(dir, "ceph-osd.0.asok"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	clock := newFakeClock()
	osd := &fakeOSD{clock: clock, start: clock.Now(), perMinute: map[int]int{}}
	go osd.serve(t, listener)
	return dir, osd, clock
}

func unloadPolicy(t *testing.T, engine *Engine, handle string) {
	t.Helper()
	if _, err := engine.Handle(t.Context(), &pb.CollectionPolicyRequest{
		Action: &pb.CollectionPolicyRequest_Unload{Unload: handle},
	}); err != nil {
		t.Fatal(err)
	}
}

// TestReloadingCannotBreakTheCap loads, collects and unloads the hostile
// policy 20 times per 5 s for 5 fake minutes beside the example. The socket
// never sees more than 30 commands in any sliding minute, and every record
// type of the example keeps getting records.
func TestReloadingCannotBreakTheCap(t *testing.T) {
	t.Parallel()
	dir, osd, clock := newFakeSocket(t)
	engine, registry := newBudgetEngine(t, dir)
	engine.exchanges.now = clock.Now
	loadDocument(t, engine, exampleDocument(t, dir))
	example := registry.probeIDs("policy.ceph-osd.")
	for cycle := range 60 {
		for range 20 {
			reply, err := engine.Handle(t.Context(), &pb.CollectionPolicyRequest{
				Action: &pb.CollectionPolicyRequest_Load{Load: hostilePolicy(t, dir)},
			})
			if err != nil || reply.Result.GetHandle() == "" {
				t.Fatalf("load: %v %v", reply, err)
			}
			listLimitations(t, registry, "policy.hostile.hostile")
			unloadPolicy(t, engine, reply.Result.GetHandle())
		}
		requireListed(t, registry, example, cycle)
		clock.advance(5 * time.Second)
	}
	osd.requireSlidingCap(t)
}

// TestFifteenPoliciesStayWithinTheCap loads 15 hostile policies and the
// example: the socket stays within the cap in every sliding minute, and the
// example is told, at load and in its records, that the budget is too small.
func TestFifteenPoliciesStayWithinTheCap(t *testing.T) {
	t.Parallel()
	dir, osd, clock := newFakeSocket(t)
	engine, registry := newBudgetEngine(t, dir)
	engine.exchanges.now = clock.Now
	hostile := make([]string, 0, 15)
	for index := range 15 {
		name := fmt.Sprintf("hostile%d", index)
		loadDocument(t, engine, namedHostile(t, dir, name))
		hostile = append(hostile, registry.probeIDs("policy."+name+".")...)
	}
	reply, err := engine.Handle(t.Context(), &pb.CollectionPolicyRequest{
		Action: &pb.CollectionPolicyRequest_Load{Load: exampleDocument(t, dir)},
	})
	if err != nil || reply.Result.GetHandle() == "" {
		t.Fatalf("load example: %v %v", reply, err)
	}
	if warned := reply.Result.GetWarnings(); len(warned) == 0 ||
		!strings.Contains(warned[len(warned)-1].GetMessage(), "command_budget") {
		t.Fatalf("the example was not warned at load: %v", warned)
	}
	example := registry.probeIDs("policy.ceph-osd.")
	var told bool
	for range 60 {
		for _, id := range hostile {
			listLimitations(t, registry, id)
		}
		for _, id := range example {
			for _, text := range listLimitations(t, registry, id) {
				told = told || strings.Contains(text, "command budget")
			}
		}
		clock.advance(5 * time.Second)
	}
	if !told {
		t.Fatal("the example was never told that the budget is used up")
	}
	osd.requireSlidingCap(t)
}

// renamedLoads runs the hostile policy under a new name each time: load,
// collect, unload. It returns the next counter.
func renamedLoads(t *testing.T, engine *Engine, registry *testRegistry, dir string, counter, times int) int {
	t.Helper()
	for range times {
		name := fmt.Sprintf("renamed%d", counter)
		counter++
		reply, err := engine.Handle(t.Context(), &pb.CollectionPolicyRequest{
			Action: &pb.CollectionPolicyRequest_Load{Load: namedHostile(t, dir, name)},
		})
		if err != nil || reply.Result.GetHandle() == "" {
			t.Fatalf("load %s: %v %v", name, reply, err)
		}
		listLimitations(t, registry, "policy."+name+".hostile")
		unloadPolicy(t, engine, reply.Result.GetHandle())
	}
	return counter
}

// TestRenamedLoadsBehaveAsOnePolicy loads greedy policies under a new name
// each time beside the example, which was loaded first. Their charges are
// taken over by the next one, so they never take the example's share, and the
// example keeps getting records in every cycle. The two cases are two renamed
// loads per minute and four per 5 s.
func TestRenamedLoadsBehaveAsOnePolicy(t *testing.T) {
	t.Parallel()
	for name, perCycle := range map[string]int{"two per minute": 0, "four per 5 s": 4} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, osd, clock := newFakeSocket(t)
			engine, registry := newBudgetEngine(t, dir)
			engine.exchanges.now = clock.Now
			loadDocument(t, engine, exampleDocument(t, dir))
			example := registry.probeIDs("policy.ceph-osd.")
			counter := 0
			for cycle := range 60 {
				switch {
				case perCycle != 0:
					counter = renamedLoads(t, engine, registry, dir, counter, perCycle)
				case cycle%6 == 0:
					counter = renamedLoads(t, engine, registry, dir, counter, 1)
				}
				requireListed(t, registry, example, cycle)
				clock.advance(5 * time.Second)
			}
			osd.requireSlidingCap(t)
		})
	}
}
