//go:build linux

package policyengine

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/policy"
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

func loadDocument(t *testing.T, engine *Engine, document *pb.CollectionPolicy) {
	t.Helper()
	reply, err := engine.Handle(t.Context(), &pb.CollectionPolicyRequest{
		Action: &pb.CollectionPolicyRequest_Load{Load: document},
	})
	if err != nil || reply.Result.GetHandle() == "" {
		t.Fatalf("load %s: %v %v", document.GetMetadata().GetName(), reply, err)
	}
}

func newSocketEngine(t *testing.T, dir string) (*Engine, *testRegistry) {
	t.Helper()
	registry := &testRegistry{probes: map[string]extension.Probe{}}
	engine, err := New(t.Context(), &Options{
		Registry: registry,
		Grants: &pb.CollectionGrants{Sources: []*pb.SourceGrant{{
			Kind: pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET, PathGlobs: []string{dir + "/ceph-osd.{osd:uint}.asok"},
			Owners: []string{currentUser(t).Username}, DataClasses: []pb.DataClass{pb.DataClass_DATA_CLASS_READ},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	return engine, registry
}

// TestOnePolicysLimitsDoNotFailAnother loads a policy whose response cap is
// one byte, then a normal policy asking the same socket the same question.
// The first gets TOO_LARGE; the second gets its answer, because the shared
// exchange runs with the engine's limits.
func TestOnePolicysLimitsDoNotFailAnother(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	startCeph(t, dir+"/ceph-osd.0.asok", reply(`{"version":"21.2.2"}`))
	engine, registry := newSocketEngine(t, dir)
	tiny := compileSocketPolicy(t, "tiny", dir).Document()
	tiny.GetSpec().GetSources()[0].MaxResponseBytes = 1
	loadDocument(t, engine, tiny)
	batch, err := registry.probe("policy.tiny.version").Collect(t.Context(), &v1.Request{Operation: v1.Operation_LIST})
	if err != nil || len(batch.GetRecords()) != 0 {
		t.Fatalf("tiny = %v, %v", batch, err)
	}
	if normal := loadAndCollect(t, engine, registry, "normal", dir); len(normal.GetRecords()) != 1 {
		t.Fatalf("the normal policy was served the tiny policy's failure: %v", normal)
	}
}

// fakeClock is time the test moves by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func socketKey(request string) exchangeKey {
	return exchangeKey{kind: pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET, path: "/run/ceph/a.asok", request: request}
}

func newClockedCache(t *testing.T) (*exchangeCache, *fakeClock) {
	t.Helper()
	cache := newExchangeCache(t.Context(), policy.NewMemory(1))
	clock := newFakeClock()
	cache.now = clock.Now
	return cache, clock
}

// TestSocketCommandRateIsBounded admits policy.MaxSocketCommandsPerMinute
// exchanges per socket and minute to a lone policy, whatever the arguments,
// and admits again once they are a minute old.
func TestSocketCommandRateIsBounded(t *testing.T) {
	t.Parallel()
	cache, clock := newClockedCache(t)
	for index := range policy.MaxSocketCommandsPerMinute + 1 {
		if admitted := cache.admit(
			socketKey(strconv.Itoa(index)),
			"a",
		); admitted != (index < policy.MaxSocketCommandsPerMinute) {
			t.Fatalf("command %d admitted = %v", index, admitted)
		}
	}
	if !cache.admit(exchangeKey{kind: pb.SourceKind_SOURCE_KIND_FILE, path: "/run/ceph/a.asok"}, "a") {
		t.Fatal("a file read counted against a socket's command rate")
	}
	clock.advance(time.Minute)
	if !cache.admit(socketKey("again"), "a") {
		t.Fatal("a minute later the socket was still refused")
	}
}

// TestLenderGetsItsPartBack lets one policy borrow the whole budget while
// the other is idle; when the other asks, it is admitted at once, and the
// borrower is held to its own part again.
func TestLenderGetsItsPartBack(t *testing.T) {
	t.Parallel()
	cache, _ := newClockedCache(t)
	for index := range policy.MaxSocketCommandsPerMinute {
		if !cache.admit(socketKey(strconv.Itoa(index)), "borrower") {
			t.Fatalf("the lone borrower was refused command %d", index)
		}
	}
	for index := range policy.MaxSocketCommandsPerMinute / 2 {
		if !cache.admit(socketKey("lender"+strconv.Itoa(index)), "lender") {
			t.Fatalf("the lender was refused its part at command %d", index)
		}
	}
	if cache.admit(socketKey("lender-more"), "lender") {
		t.Fatal("the lender went beyond its part on a spent socket")
	}
	if cache.admit(socketKey("0"), "borrower") {
		t.Fatal("the borrower kept the lender's part")
	}
}

// TestRequestsOfOnePolicyTakeTurns fills a policy's part with 15 variants of
// one command beside a second policy. The unspent rest of the budget then
// goes to the variants in turn, the least used first, and stops at the
// budget.
func TestRequestsOfOnePolicyTakeTurns(t *testing.T) {
	t.Parallel()
	cache, _ := newClockedCache(t)
	variant := func(index int) exchangeKey { return socketKey("variant" + strconv.Itoa(index)) }
	if !cache.admit(socketKey("other"), "other") {
		t.Fatal("the second policy was refused")
	}
	for index := range 15 {
		if !cache.admit(variant(index), "hostile") {
			t.Fatalf("variant %d was refused within the policy's part", index)
		}
	}
	if !cache.admit(variant(0), "hostile") {
		t.Fatal("the first borrowed turn was refused")
	}
	if cache.admit(variant(0), "hostile") {
		t.Fatal("a variant took a second turn before its siblings")
	}
	for index := 1; index < 14; index++ {
		if !cache.admit(variant(index), "hostile") {
			t.Fatalf("variant %d was refused its turn", index)
		}
	}
	if cache.admit(variant(14), "hostile") {
		t.Fatal("the budget was exceeded by borrowing")
	}
}

// TestOversizedLoadIsRefusedBeforeRegistering loads a policy whose reply
// would exceed the limit: nothing registers, and the slot stays free.
func TestOversizedLoadIsRefusedBeforeRegistering(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	engine, registry := newSocketEngine(t, dir)
	document := compileSocketPolicy(t, "large", dir).Document()
	record := document.GetSpec().GetRecords()[0]
	for index := range 2 {
		copied := proto.CloneOf(record)
		copied.Type = "Version" + strconv.Itoa(index)
		document.Spec.Records = append(document.Spec.Records, copied)
	}
	values := make([]string, policy.MaxEnumValues)
	for index := range values {
		values[index] = "v" + strconv.Itoa(index)
	}
	for _, declared := range document.GetSpec().GetRecords() {
		for index := range 60 {
			declared.Fields = append(declared.Fields, &pb.Field{
				Name: fmt.Sprintf("e%02d", index) + strings.Repeat("n", 60), Id: uint32(index + 3),
				Type: pb.FieldType_FIELD_TYPE_ENUM, Values: values,
				From: &pb.FieldSource{Selector: &pb.FieldSource_Path{Path: ".version"}},
			})
		}
	}
	_, err := engine.Handle(t.Context(), &pb.CollectionPolicyRequest{
		Action: &pb.CollectionPolicyRequest_Load{Load: document},
	})
	if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != v1.Code_RESOURCE_EXHAUSTED {
		t.Fatalf("oversized load = %v", err)
	}
	if len(registry.probes) != 0 || len(engine.order) != 0 {
		t.Fatal("an oversized load registered probes or took a slot")
	}
}

func loadAndCollect(t *testing.T, engine *Engine, registry *testRegistry, name, dir string) *v1.Batch {
	t.Helper()
	loadDocument(t, engine, compileSocketPolicy(t, name, dir).Document())
	batch, err := registry.probe("policy."+name+".version").
		Collect(t.Context(), &v1.Request{Operation: v1.Operation_LIST})
	if err != nil {
		t.Fatal(err)
	}
	return batch
}
