//go:build linux

package policyengine

import (
	"context"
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

// admit is admitLocked for tests, which hold no lock.
func (c *exchangeCache) admit(key exchangeKey, owner string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.admitLocked(key, owner, c.now())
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
	cache.join("a")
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

// TestLenderGetsItsPartBack lets one policy borrow while the other is idle;
// the borrower never takes what the other has not used yet, so the other is
// admitted at once and the socket never passes the cap.
func TestLenderGetsItsPartBack(t *testing.T) {
	t.Parallel()
	cache, _ := newClockedCache(t)
	cache.join("borrower")
	cache.join("lender")
	admitted := 0
	for index := range 2 * policy.MaxSocketCommandsPerMinute {
		if cache.admit(socketKey(strconv.Itoa(index)), "borrower") {
			admitted++
		}
	}
	if admitted != policy.MaxSocketCommandsPerMinute/2 {
		t.Fatalf("the borrower got %d commands while the lender was idle", admitted)
	}
	for index := range policy.MaxSocketCommandsPerMinute / 2 {
		if !cache.admit(socketKey("lender"+strconv.Itoa(index)), "lender") {
			t.Fatalf("the lender was refused its part at command %d", index)
		}
	}
	if cache.admit(socketKey("more"), "lender") || cache.admit(socketKey("more"), "borrower") {
		t.Fatal("the socket went beyond the cap")
	}
}

// TestUnloadedPolicyKeepsItsCharge keeps the commands of an unloaded policy
// in the total until their minute is over, and charges a reload to the same
// name, so loading again and again gains nothing.
func TestUnloadedPolicyKeepsItsCharge(t *testing.T) {
	t.Parallel()
	cache, clock := newClockedCache(t)
	cache.join("steady")
	for round := range 20 {
		cache.join("flapper")
		for index := range policy.MaxSocketCommandsPerMinute {
			cache.admit(socketKey(strconv.Itoa(round*100+index)), "flapper")
		}
		cache.leave("flapper")
	}
	if got := len(cache.recent["/run/ceph/a.asok"]); got > policy.MaxSocketCommandsPerMinute/2 {
		t.Fatalf("reloading gave %d commands in one minute", got)
	}
	if !cache.admit(socketKey("steady"), "steady") {
		t.Fatal("the steady policy was refused its share")
	}
	clock.advance(time.Minute)
	if !cache.admit(socketKey("later"), "flapper") {
		t.Fatal("a minute later the flapper was still refused")
	}
}

// TestEditAndReloadWaitsAtMostAMinute reloads one policy, with its own name or
// a new one, after it used the whole budget: it waits for the minute to pass,
// and a renamed copy takes over the charges instead of getting a fresh share.
func TestEditAndReloadWaitsAtMostAMinute(t *testing.T) {
	t.Parallel()
	for _, reloaded := range []string{"edit", "renamed"} {
		t.Run(reloaded, func(t *testing.T) {
			t.Parallel()
			cache, clock := newClockedCache(t)
			cache.join("edit")
			for index := range policy.MaxSocketCommandsPerMinute {
				cache.admit(socketKey(strconv.Itoa(index)), "edit")
			}
			cache.leave("edit")
			clock.advance(10 * time.Second)
			cache.join(reloaded)
			if cache.admit(socketKey("again"), reloaded) {
				t.Fatal("the reloaded policy got a fresh share within the minute")
			}
			clock.advance(time.Minute)
			if !cache.admit(socketKey("again"), reloaded) {
				t.Fatal("the reloaded policy still waited after the minute")
			}
		})
	}
}

// TestOlderPolicyKeepsItsShareFromRenamedLoads lets renamed loads use their
// share, one after the other: an older policy still gets its own.
func TestOlderPolicyKeepsItsShareFromRenamedLoads(t *testing.T) {
	t.Parallel()
	cache, _ := newClockedCache(t)
	cache.join("honest")
	for round := range 10 {
		name := "renamed" + strconv.Itoa(round)
		cache.join(name)
		for index := range policy.MaxSocketCommandsPerMinute {
			cache.admit(socketKey(strconv.Itoa(round*100+index)), name)
		}
		cache.leave(name)
	}
	for index := range policy.MaxSocketCommandsPerMinute / 2 {
		if !cache.admit(socketKey("honest"+strconv.Itoa(index)), "honest") {
			t.Fatalf("the honest policy was refused its share at command %d", index)
		}
	}
}

// TestRequestsOfOnePolicyTakeTurns lets a lone policy send 15 variants of one
// command: each gets an equal part, a request seen for the first time is
// admitted while the policy has room, and the cap holds.
func TestRequestsOfOnePolicyTakeTurns(t *testing.T) {
	t.Parallel()
	cache, _ := newClockedCache(t)
	cache.join("hostile")
	variant := func(index int) exchangeKey { return socketKey("variant" + strconv.Itoa(index)) }
	for index := range 15 {
		if !cache.admit(variant(index), "hostile") {
			t.Fatalf("variant %d was refused", index)
		}
	}
	if !cache.admit(socketKey("honest"), "hostile") {
		t.Fatal("a new request was refused while the policy had room")
	}
	for index := range 15 {
		if !cache.admit(variant(index), "hostile") && index < 14 {
			t.Fatalf("variant %d was refused its turn", index)
		}
	}
	if cache.admit(variant(0), "hostile") {
		t.Fatal("the cap was exceeded")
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

// TestRefusalIsNotSharedWithAPolicyWithRoom asks one question first as a
// policy that is over its share, then as one within its share: the first is
// refused, the second is charged, runs it and gets the answer.
func TestRefusalIsNotSharedWithAPolicyWithRoom(t *testing.T) {
	t.Parallel()
	cache, _ := newClockedCache(t)
	cache.join("greedy")
	cache.join("honest")
	for index := range policy.MaxSocketCommandsPerMinute / 2 {
		cache.admit(socketKey("own"+strconv.Itoa(index)), "greedy")
	}
	run := func(context.Context, func(int64) error) ([]byte, error) { return []byte("{}"), nil }
	key := socketKey("shared")
	if _, err := cache.get(t.Context(), key, "greedy", freshness{ttl: time.Minute}, run); err == nil {
		t.Fatal("the policy over its share was admitted")
	}
	if data, err := cache.get(
		t.Context(),
		key,
		"honest",
		freshness{ttl: time.Minute},
		run,
	); err != nil ||
		string(data) != "{}" {
		t.Fatalf("the policy within its share got %q, %v", data, err)
	}
}
