package policy_test

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

const maskPolicy = `apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: mask, version: 1.0.0}
spec:
  platforms: [linux]
  interval: {default: 15s}
  sources:
    - name: osd
      kind: ceph_admin_socket
      instances: [{glob: '/run/ceph/ceph-osd.{osd:uint}.asok'}]
      owners: [ceph]
      data_class: [read, read_sensitive]
  requests:
    - {name: config, source: osd, command: config diff}
    - {name: again, source: osd, command: config diff}
  records:
    - type: Whole
      foreach: {request: config, path: .}
      identity: [whole]
      fields:
        - {name: whole, id: 1, type: string, max_length: 16, from: {path: ., transform: hash}}
        - {name: diff, id: 2, type: string, max_length: 16, from: {path: .diff, transform: hash}}
        - {name: count, id: 3, type: uint64, from: {path: .diff, transform: len}}
        - {name: secret, id: 4, type: string, max_length: 16, from: {path: .diff.rgw_keystone_admin_password.final, transform: hash}}
        - {name: present, id: 5, type: bool, from: {path: .diff.rgw_keystone_admin_password, transform: exists}}
        - {name: text, id: 6, type: string, max_length: 4096, from: {path: .diff}}
        - {name: joined, id: 7, type: string, max_length: 16, from: {join: {request: again, index: '.diff.{o}', key: [.name], path: .final}, transform: hash}}
    - type: Option
      foreach: {request: config, path: '.diff.{option}'}
      identity: [option]
      fields:
        - {name: option, id: 1, type: string, max_length: 128, from: {bind: option}}
        - {name: value, id: 2, type: string, max_length: 16, from: {path: ., transform: hash}}
        - {name: final, id: 3, type: string, max_length: 1024, sensitive: true, from: {path: .final}}
        - {name: members, id: 4, type: uint64, from: {path: ., transform: len}}
`

// TestMaskedSecretsNeverReachOutput puts a marker into every place the
// catalog masks, in keys and values, and changes it. No output may change:
// no record, identity, hash, length or limitation.
func TestMaskedSecretsNeverReachOutput(t *testing.T) {
	t.Parallel()
	compiled := compileText(t, "mask.yaml", maskPolicy)
	render := func(marker string) string {
		response := fmt.Sprintf(`{"name":"rgw_keystone_admin_password","diff":{`+
			`"osd_max_backfills":{"default":1,"final":3},`+
			`"rgw_keystone_admin_password":{"default":"","final":"%[1]s","mon":"%[1]s"},`+
			`"%[1]s_key":{"final":"%[1]s"},`+
			`"rgw_keystone_admin_token":"%[1]s"}}`, marker)
		sources := &memorySources{
			paths:     map[string][]string{"osd": {"/run/ceph/ceph-osd.0.asok"}},
			responses: map[string][]byte{"config": []byte(response), "again": []byte(response)},
		}
		result, err := compiled.Collect(context.Background(), sources, grant(true))
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for _, record := range result.Records {
			fmt.Fprintf(&out, "%s %q %x\n", record.Type, record.ID, record.Payload)
		}
		for _, limitation := range result.Limitations {
			out.WriteString(protojson.Format(limitation) + "\n")
		}
		fmt.Fprintf(&out, "partial=%v incomplete=%v nodes=%d", result.Partial, result.Incomplete, result.Nodes)
		return out.String()
	}
	first, second := render("hunter2"), render("hunter3")
	if first != second {
		t.Fatalf("output depends on a masked secret:\n%s\n---\n%s", first, second)
	}
	if strings.Contains(first, "hunter") {
		t.Fatalf("output contains a masked secret:\n%s", first)
	}
	if !strings.Contains(first, "Option") {
		t.Fatalf("unmasked options are missing:\n%s", first)
	}
}

// TestHostileValuesAreRefusedBeforeDecoding gives transforms 8 MiB values
// that cannot fit their fields. They are refused without decoding: the
// collection allocates far less than the value.
//
//nolint:paralleltest // measures process-wide allocation, so no other test may run
func TestHostileValuesAreRefusedBeforeDecoding(t *testing.T) {
	const size = 8 << 20
	compiled := compileText(t, "hostile.yaml", `apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: hostile, version: 1.0.0}
spec:
  platforms: [linux]
  interval: {default: 15s}
  sources:
    - name: osd
      kind: ceph_admin_socket
      instances: [{glob: '/run/ceph/ceph-osd.{osd:uint}.asok'}]
      owners: [ceph]
      max_response_bytes: 8MiB
      data_class: [read]
  requests:
    - {name: perf, source: osd, command: perf dump}
  records:
    - type: Hostile
      foreach: {request: perf, path: .}
      identity: [osd]
      fields:
        - {name: osd, id: 1, type: uint64, from: {label: osd}}
        - {name: text, id: 2, type: string, max_length: 16, from: {path: .text}}
        - {name: escaped, id: 3, type: string, max_length: 16, from: {path: .escaped}}
        - {name: number, id: 4, type: uint64, from: {path: .number}}
        - {name: whole, id: 5, type: string, max_length: 16, from: {path: ., transform: hash}}
`)
	part := size / 5
	response := `{"text":"` + strings.Repeat("a", part) + `","escaped":"` + strings.Repeat(`\u0041`, part/6) +
		`","number":` + strings.Repeat("7", part) + `}`
	sources := &memorySources{
		paths:     map[string][]string{"osd": {"/run/ceph/ceph-osd.0.asok"}},
		responses: map[string][]byte{"perf": []byte(response)},
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	result, err := compiled.Collect(context.Background(), sources, grant(false))
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > size/4 {
		t.Fatalf("collection allocated %d bytes for an %d byte response", allocated, size)
	}
	invalid := 0
	for _, limitation := range result.Limitations {
		if limitation.GetCode() == pb.LimitationCode_LIMITATION_CODE_FIELD_INVALID {
			invalid += int(limitation.GetCount())
		}
	}
	if invalid != 4 || len(result.Records) != 1 {
		t.Fatalf("invalid = %d, records = %d, limitations %v", invalid, len(result.Records), result.Limitations)
	}
}

const joinPolicyHead = `apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: joins, version: 1.0.0}
spec:
  platforms: [linux]
  interval: {default: 15s}
  sources:
    - name: osd
      kind: ceph_admin_socket
      instances: [{glob: '/run/ceph/ceph-osd.{osd:uint}.asok'}]
      owners: [ceph]
      max_response_bytes: 8MiB
      data_class: [read]
  requests:
    - {name: status, source: osd, command: status}
    - {name: schema, source: osd, command: perf schema}
  records:
    - type: Joined
      foreach: {request: status, path: .}
      identity: [osd]
      fields:
        - {name: osd, id: 1, type: uint64, from: {label: osd}}
`

func joinPolicy(joins int) string {
	var text strings.Builder
	text.WriteString(joinPolicyHead)
	for index := range joins {
		fmt.Fprintf(&text, "        - {name: j%d, id: %d, type: uint64, from: {join: {request: schema, "+
			"index: '.{k}', key: [.missing%d], path: .v}}}\n", index, index+2, index)
	}
	return text.String()
}

// TestJoinIndexIsBuiltOncePerPath measures real allocation: joins that use
// one request and index path share one index, so 32 joins allocate about as
// much as one.
//
//nolint:paralleltest // measures process-wide allocation, so no other test may run
func TestJoinIndexIsBuiltOncePerPath(t *testing.T) {
	const members = 200000
	var schema strings.Builder
	schema.WriteString("{")
	for index := range members {
		if index > 0 {
			schema.WriteString(",")
		}
		fmt.Fprintf(&schema, `"k%d":{"v":%d}`, index, index)
	}
	schema.WriteString("}")
	responses := map[string][]byte{"status": []byte(`{}`), "schema": []byte(schema.String())}
	allocated := func(joins int) uint64 {
		compiled := compileText(t, "joins.yaml", joinPolicy(joins))
		sources := &memorySources{
			paths:     map[string][]string{"osd": {"/run/ceph/ceph-osd.0.asok"}},
			responses: responses,
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if _, err := compiled.Collect(context.Background(), sources, grant(false)); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	one, many := allocated(1), allocated(32)
	if many > 2*one {
		t.Fatalf("32 joins on one index path allocated %d bytes, one join %d", many, one)
	}
}

// TestMemoryBudgetBoundsTheCollection gives a collection a budget smaller
// than its parsed responses. The engine reports MEMORY_LIMIT instead of
// growing, and returns every byte when it finishes.
func TestMemoryBudgetBoundsTheCollection(t *testing.T) {
	t.Parallel()
	compiled := compileText(t, "joins.yaml", joinPolicy(1))
	var schema strings.Builder
	schema.WriteString("[")
	for index := range 100000 {
		if index > 0 {
			schema.WriteString(",")
		}
		fmt.Fprintf(&schema, "%d", index)
	}
	schema.WriteString("]")
	sources := &memorySources{
		paths:     map[string][]string{"osd": {"/run/ceph/ceph-osd.0.asok", "/run/ceph/ceph-osd.1.asok"}},
		responses: map[string][]byte{"status": []byte(`{}`), "schema": []byte(schema.String())},
	}
	memory := policy.NewMemory(1 << 20)
	options := grant(false)
	options.Memory = memory
	result, err := compiled.Collect(context.Background(), sources, options)
	if err != nil {
		t.Fatal(err)
	}
	limited := false
	for _, limitation := range result.Limitations {
		limited = limited || limitation.GetCode() == pb.LimitationCode_LIMITATION_CODE_MEMORY_LIMIT
	}
	if !limited || !result.Partial {
		t.Fatalf("no memory limitation: %v", result.Limitations)
	}
	if used := memory.InUse(); used != 0 {
		t.Fatalf("%d bytes still charged after the collection", used)
	}
}

// TestIdenticalCommandsRunOncePerPoll proves requests with the same bytes
// share one exchange per instance and poll.
func TestIdenticalCommandsRunOncePerPoll(t *testing.T) {
	t.Parallel()
	compiled := compileText(t, "mask.yaml", maskPolicy)
	sources := &countingSources{
		paths:     map[string][]string{"osd": {"/run/ceph/ceph-osd.0.asok"}},
		responses: map[string][]byte{"config": []byte(`{"diff":{}}`), "again": []byte(`{"diff":{}}`)}}
	if _, err := compiled.Collect(context.Background(), sources, grant(true)); err != nil {
		t.Fatal(err)
	}
	if sources.fetches != 1 {
		t.Fatalf("config diff was sent %d times in one poll", sources.fetches)
	}
}

type countingSources struct {
	memorySources

	fetches int
}

func (c *countingSources) Fetch(ctx context.Context, request *policy.Request, instance *policy.Instance) ([]byte,
	error,
) {
	c.fetches++
	return c.memorySources.Fetch(ctx, request, instance)
}

// TestUndefinedEnumNumbersAreRefused sends enum numbers a newer schema might
// define, in a hand-made document and grant. Both are refused, as unknown
// fields are.
func TestUndefinedEnumNumbersAreRefused(t *testing.T) {
	t.Parallel()
	document := compileFile(t, examples+"/ceph-osd/policy.yaml").Document()
	document.GetSpec().GetRecords()[0].GetForeach().When = &pb.Predicate{Is: pb.JsonKind(99)}
	if _, diagnostics := policy.Compile(document); len(diagnostics) == 0 {
		t.Fatal("an undefined enum number compiled")
	}
	grants := &pb.CollectionGrants{Sources: []*pb.SourceGrant{{
		Kind: pb.SourceKind_SOURCE_KIND_FILE, PathGlobs: []string{"/srv/a.json"}, Owners: []string{"root"},
		DataClasses: []pb.DataClass{pb.DataClass(99)},
	}}}
	if err := policy.ValidateGrants(grants); err == nil {
		t.Fatal("a grant with an undefined enum number was accepted")
	}
}

// TestDeniedPathAliases covers spellings of refused directories.
func TestDeniedPathAliases(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"/var/run/credentials/unit/x", "/home/user/.docker/config.json", "/home/user/state.json",
		"/ETC/SSH/ssh_host_rsa_key.pub", "/private/etc/ssh/x", "/private/var/run/credentials/x",
		"/srv/.hidden/state.json", "/root/x", "/Proc/1/status", "/srv/app/../../etc/shadow",
		"/run/containers/0/auth.json", "/etc/containers/auth.json", "/var/run/user/1000/x.json",
		"/srv/registry/auth.json", "/var/lib/kubelet/config.json", "/private/var/lib/kubelet/config.json",
	} {
		if policy.DeniedPath(path) == "" {
			t.Errorf("%s is not refused", path)
		}
	}
	for _, path := range []string{"/var/lib/app/state.json", "/run/ceph/ceph-osd.0.asok", "/etc/pve/nodes/a/lrm_status"} {
		if reason := policy.DeniedPath(path); reason != "" {
			t.Errorf("%s is refused: %s", path, reason)
		}
	}
}

// TestHashIsKeyedPerSession proves a keyed hash cannot be reproduced from a
// guessed value without the key, and stays stable within one key.
func TestHashIsKeyedPerSession(t *testing.T) {
	t.Parallel()
	compiled := compileText(t, "hash.yaml", joinPolicyHead+
		"        - {name: object, id: 2, type: string, max_length: 16, from: {path: .object, transform: hash}}\n"+
		"        - {name: joined, id: 3, type: uint64, from: {join: {request: schema, index: '.{k}', key: [.object], "+
		"path: .v}}}\n")
	sources := &memorySources{
		paths:     map[string][]string{"osd": {"/run/ceph/ceph-osd.0.asok"}},
		responses: map[string][]byte{"status": []byte(`{"object":"rbd_data.1234"}`), "schema": []byte(`{}`)},
	}
	payload := func(key []byte) string {
		options := grant(false)
		options.HashKey = key
		result, err := compiled.Collect(context.Background(), sources, options)
		if err != nil || len(result.Records) != 1 {
			t.Fatalf("result = %v, err = %v", result, err)
		}
		return string(result.Records[0].Payload)
	}
	plain, first, again, second := payload(nil), payload([]byte("key one")), payload([]byte("key one")),
		payload([]byte("key two"))
	if first == plain || first == second || first != again {
		t.Fatal("the hash is not keyed, or not stable within one key")
	}
}

// TestRecordTypesSeeOnlyTheirLimitations: a record type is concerned by its
// own record, the requests it reads and their sources, not by another type's.
func TestRecordTypesSeeOnlyTheirLimitations(t *testing.T) {
	t.Parallel()
	records := compileFile(t, examples+"/ceph-osd/policy.yaml").Records()
	osd, ops := records[0], records[len(records)-2]
	if ops.Type != "OsdHistoricOp" {
		t.Fatalf("unexpected record order: %s", ops.Type)
	}
	if !osd.Concerns("/spec/requests/0") || !osd.Concerns("/spec/sources/0") || !osd.Concerns("") {
		t.Fatalf("OSD records miss their own limitations: %v", osd.Pointers)
	}
	if osd.Concerns("/spec/requests/4") || ops.Concerns("/spec/records/0/fields/1") {
		t.Fatal("a record type sees another type's limitations")
	}
}
