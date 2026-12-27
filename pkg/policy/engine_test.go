package policy_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

// memorySources serves fixed responses by request name for every instance.
type memorySources struct {
	paths     map[string][]string
	responses map[string][]byte
	failures  map[string]pb.LimitationCode
}

func (m *memorySources) Instances(_ context.Context, source *policy.Source) ([]policy.Instance, error) {
	instances := make([]policy.Instance, 0, len(m.paths[source.Name()]))
	for _, path := range m.paths[source.Name()] {
		instances = append(instances, policy.Instance{Path: path, Peer: &v1.ProcessRef{Pid: 1, StartToken: 7}})
	}
	return instances, nil
}

func (m *memorySources) Fetch(_ context.Context, request *policy.Request, _ *policy.Instance) ([]byte, error) {
	if code, failed := m.failures[request.Name()]; failed {
		return nil, &policy.FetchError{Code: code}
	}
	return m.responses[request.Name()], nil
}

const boundPolicy = `apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: bound, version: 1.0.0}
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
    - {name: schema, source: osd, command: perf schema}
    - {name: status, source: osd, command: status}
  records:
    - type: Entry
      foreach: {request: perf, path: '.{group}.{counter}', when: {is: object, exists: .tail}}
      identity: [group, counter]
      fields:
        - {name: group, id: 1, type: string, max_length: 64, from: {bind: group}}
        - {name: counter, id: 2, type: string, max_length: 64, from: {bind: counter}}
        - {name: filtered, id: 3, type: uint64, from: {path: '.items[name=last].v'}}
        - {name: shared, id: 4, type: uint64, from: {request: status, path: '.list[k=last].v'}}
        - name: joined
          id: 5
          type: uint64
          from: {join: {request: schema, index: '.{g}', key: [.ref], path: '.list[k=last].v'}}
        - {name: size, id: 6, type: uint64, from: {path: .items, transform: len}}
`

// adversarial builds responses where a naive engine would rescan large
// arrays for every match: every match filters its own array, reads one shared
// absolute path and joins to the same large index entry.
func adversarial(groups, counters, width, sharedWidth int) map[string][]byte {
	list := make([]string, 0, sharedWidth)
	for index := range sharedWidth {
		list = append(list, fmt.Sprintf(`{"k":"x%d","v":%d}`, index, index))
	}
	list = append(list, `{"k":"last","v":1}`)
	shared := `{"list":[` + strings.Join(list, ",") + `]}`
	items := make([]string, 0, width)
	for index := range width {
		items = append(items, fmt.Sprintf(`{"name":"n%d","v":%d}`, index, index))
	}
	items = append(items, `{"name":"last","v":2}`)
	entry := `{"ref":"hot","tail":1,"items":[` + strings.Join(items, ",") + `]}`
	groupTexts := make([]string, 0, groups)
	for group := range groups {
		members := make([]string, 0, counters)
		for counter := range counters {
			members = append(members, fmt.Sprintf(`"c%d":%s`, counter, entry))
		}
		groupTexts = append(groupTexts, fmt.Sprintf(`"g%d":{%s}`, group, strings.Join(members, ",")))
	}
	return map[string][]byte{
		"perf":   []byte("{" + strings.Join(groupTexts, ",") + "}"),
		"schema": []byte(`{"hot":` + shared + `}`),
		"status": []byte(shared),
	}
}

// TestMappingWorkIsLinear proves the static bound on adversarial input: the
// engine's work is at most a small multiple of response size times fields,
// and four times the input costs about four times the work.
func TestMappingWorkIsLinear(t *testing.T) {
	t.Parallel()
	compiled := compileText(t, "bound.yaml", boundPolicy)
	const fields = 6
	run := func(groups, counters, width, sharedWidth int) *policy.Result {
		sources := &memorySources{
			paths:     map[string][]string{"osd": {"/run/ceph/ceph-osd.0.asok"}},
			responses: adversarial(groups, counters, width, sharedWidth),
		}
		result, err := compiled.Collect(context.Background(), sources, grant(false))
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Records) != groups*counters || result.Partial {
			t.Fatalf("records = %d, partial = %v, limitations %v", len(result.Records), result.Partial,
				result.Limitations)
		}
		var size uint64
		for _, response := range sources.responses {
			size += uint64(len(response))
		}
		// Work counts nodes and the key and value bytes compared or decoded.
		if bound := 4 * (result.Nodes + size) * (fields + 1); result.Work > bound {
			t.Fatalf("work %d exceeds 4 x (nodes %d + bytes %d) x (fields + 1) = %d", result.Work, result.Nodes,
				size, bound)
		}
		return result
	}
	// Matches grow 4x and the shared arrays 4x: nodes grow about 4x, while an
	// engine that rescans shared arrays per match would do about 16x the work.
	small := run(8, 8, 4, 500)
	large := run(16, 16, 4, 2000)
	if ratio := float64(large.Work) / float64(small.Work); ratio > 1.1*float64(large.Nodes)/float64(small.Nodes) {
		t.Fatalf("work grew %.2fx while nodes grew %.2fx", ratio, float64(large.Nodes)/float64(small.Nodes))
	}
}

func TestCollectionLimitsAndFailures(t *testing.T) {
	t.Parallel()
	compiled := compileText(
		t,
		"bound.yaml",
		strings.Replace(boundPolicy, "  sources:", "  limits: {max_records: 3}\n  sources:", 1),
	)
	responses := adversarial(2, 2, 2, 2)
	cases := []struct {
		name      string
		responses map[string][]byte
		failures  map[string]pb.LimitationCode
		records   int
		code      pb.LimitationCode
	}{
		{name: "record cap", responses: responses, records: 3, code: pb.LimitationCode_LIMITATION_CODE_TRUNCATED},
		{
			name: "unparsable foreach response",
			responses: map[string][]byte{
				"perf":   []byte(`{"g":`),
				"schema": responses["schema"],
				"status": responses["status"],
			},
			code: pb.LimitationCode_LIMITATION_CODE_UNPARSABLE,
		},
		{
			name:      "busy endpoint",
			responses: responses,
			failures:  map[string]pb.LimitationCode{"perf": pb.LimitationCode_LIMITATION_CODE_BUSY},
			code:      pb.LimitationCode_LIMITATION_CODE_BUSY,
		},
		{
			name: "too deep",
			responses: map[string][]byte{
				"perf": []byte(strings.Repeat("[", 100) + strings.Repeat("]", 100)), "schema": responses["schema"],
				"status": responses["status"],
			},
			code: pb.LimitationCode_LIMITATION_CODE_UNPARSABLE,
		},
		{
			name: "duplicate keys produce one record per identity",
			responses: map[string][]byte{
				"perf":   []byte(`{"g":{"c":{"ref":"hot","tail":1,"items":[]},"c":{"ref":"hot","tail":1,"items":[]}}}`),
				"schema": responses["schema"], "status": responses["status"],
			},
			records: 1, code: pb.LimitationCode_LIMITATION_CODE_IDENTITY_CONFLICT,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			sources := &memorySources{
				paths:     map[string][]string{"osd": {"/run/ceph/ceph-osd.0.asok"}},
				responses: testCase.responses, failures: testCase.failures,
			}
			result, err := compiled.Collect(context.Background(), sources, grant(false))
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Records) != testCase.records || !result.Partial {
				t.Fatalf("records = %d (want %d), partial = %v", len(result.Records), testCase.records, result.Partial)
			}
			for _, limitation := range result.Limitations {
				if limitation.GetCode() == testCase.code {
					return
				}
			}
			t.Fatalf("missing %s in %v", testCase.code, result.Limitations)
		})
	}
}

// TestInstanceOutsideGlobsIsAContractError checks that a Sources
// implementation cannot slip an unmatched or denied path past the engine.
func TestInstanceOutsideGlobsIsAContractError(t *testing.T) {
	t.Parallel()
	compiled := compileText(t, "bound.yaml", boundPolicy)
	sources := &memorySources{paths: map[string][]string{"osd": {"/run/ceph/../../proc/1/ceph-osd.0.asok"}}}
	if _, err := compiled.Collect(context.Background(), sources, grant(false)); err == nil {
		t.Fatal("an instance outside the globs was accepted")
	}
}

// TestFailingRecordsStayLinear checks that reporting one failure per element
// of a long array does not rescan the array for every element.
func TestFailingRecordsStayLinear(t *testing.T) {
	t.Parallel()
	compiled := compileText(t, "bound.yaml", minimalPolicy(`{name: perf, source: osd, command: perf dump}`,
		`    - type: Element
      foreach: {request: perf, path: '.ops[{i}]'}
      identity: [name]
      fields:
        - {name: name, id: 1, type: string, max_length: 8, from: {path: .name}}
`))
	const elements = 20000
	response := []byte(`{"ops":[` + strings.Repeat(`{"x":1},`, elements-1) + `{"x":1}]}`)
	sources := &memorySources{
		paths:     map[string][]string{"osd": {"/var/run/ceph/ceph-osd.0.asok"}},
		responses: map[string][]byte{"perf": response},
	}
	result, err := compiled.Collect(context.Background(), sources, grant(false))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Limitations) != 1 || result.Limitations[0].GetCount() != elements {
		t.Fatalf("limitations = %v", result.Limitations)
	}
	if bound := 4 * result.Nodes * 2; result.Work > bound {
		t.Fatalf("work %d exceeds %d", result.Work, bound)
	}
}
