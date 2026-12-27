package policy_test

import (
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

const perfRecord = `    - type: Counter
      foreach: {request: perf, path: '.{group}.{counter}', when: {is: integer}}
      identity: [group, counter]
      fields:
        - {name: group, id: 1, type: string, max_length: 64, from: {bind: group}}
        - {name: counter, id: 2, type: string, max_length: 64, from: {bind: counter}}
        - {name: value, id: 3, type: uint64, from: {path: .}}
`

func minimalPolicy(request, records string) string {
	return `apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: test, version: 1.0.0}
spec:
  platforms: [linux]
  interval: {default: 15s}
  sources:
    - name: osd
      kind: ceph_admin_socket
      instances: [{glob: '/var/run/ceph/{cluster:name}-osd.{osd:uint}.asok'}]
      owners: [ceph]
      data_class: [read, read_sensitive]
  requests:
    - ` + request + `
  records:
` + records
}

func basePolicy() string {
	return minimalPolicy(`{name: perf, source: osd, command: perf dump}`, perfRecord)
}

// problems loads and compiles a document and returns every located problem.
func problems(t *testing.T, text string) []yamlload.Problem {
	t.Helper()
	document, positions, err := yamlload.Policy("policy.yaml", []byte(text))
	if err != nil {
		var loadErr *yamlload.Error
		if !errors.As(err, &loadErr) {
			t.Fatalf("unexpected error type: %v", err)
		}
		return loadErr.Problems
	}
	_, diagnostics := policy.Compile(document)
	located := make([]yamlload.Problem, 0, len(diagnostics))
	for _, diagnostic := range diagnostics {
		located = append(located, positions.Locate(diagnostic))
	}
	return located
}

func TestBasePolicyIsValid(t *testing.T) {
	t.Parallel()
	if found := problems(t, basePolicy()); len(found) != 0 {
		t.Fatalf("base policy rejected: %v", found[0].String())
	}
}

func TestRejections(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		old     string
		new     string
		code    pb.DiagnosticCode
		pointer string
		message string
	}{
		{
			"unknown key",
			"owners: [ceph]",
			"owners: [ceph]\n      ownerz: [root]",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_UNKNOWN_FIELD,
			"/spec/sources/0/ownerz",
			`did you mean "owners"`,
		},
		{"anchor", "platforms: [linux]", "platforms: &p [linux]", pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX,
			"/spec/platforms", "anchors (&p) are not allowed"},
		{"alias", "metadata: {name: test, version: 1.0.0}", "metadata: &m {name: test, version: 1.0.0}\nextra: *m",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX, "/extra", "aliases (*m) are not allowed"},
		{"merge key", "metadata: {name: test, version: 1.0.0}", "metadata: {<<: {name: test}, version: 1.0.0}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX, "/metadata", "merge keys"},
		{"duplicate key", "kind: CollectionPolicy", "kind: CollectionPolicy\nkind: CollectionPolicy",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_DUPLICATE, "/kind", "already appears at line 2"},
		{"explicit tag", "{name: test,", "{name: !!str test,", pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX,
			"/metadata/name", "explicit tags"},
		{"unquoted number", "version: 1.0.0", "version: 1.0", pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE,
			"/metadata/version", `quote it: "1.0"`},
		{"null value", "{name: test,", "{name: ,", pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE, "/metadata/name",
			"empty or null"},
		{
			"second document",
			"      data_class: [read, read_sensitive]\n",
			"      data_class: [read, read_sensitive]\n---\nkind: x\n",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX,
			"",
			"more than one document",
		},
		{"two selectors", "from: {path: .}", "from: {path: ., bind: group}", pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
			"/spec/records/0/fields/2/from/bind", "alternatives"},
		{"command outside catalog", "command: perf dump", "command: injectargs",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_NOT_IN_CATALOG, "/spec/requests/0/command", "read-only catalog"},
		{"mutating config command", "command: perf dump", "command: config set",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_NOT_IN_CATALOG, "/spec/requests/0/command", "use one of: version"},
		{"file-writing argument", "command: perf dump}", "command: perf dump, args: {output-file: /tmp/x}}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID, "/spec/requests/0/args", `"output-file" is not accepted`},
		{
			"argument injection",
			"command: perf dump}",
			`command: perf dump, args: {logger: "osd\"}\u0000{\"prefix\":\"injectargs"}}`,
			pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
			"/spec/requests/0/args",
			"must match",
		},
		{
			"proc path",
			"kind: ceph_admin_socket\n      instances: [{glob: '/var/run/ceph/{cluster:name}-osd.{osd:uint}.asok'}]",
			"kind: ceph_admin_socket\n      instances: [{glob: '/proc/{pid:uint}/root/run/ceph.asok'}]",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_DENIED_PATH,
			"/spec/sources/0/instances/0/glob",
			"below /proc",
		},
		{"pve private path", "'/var/run/ceph/{cluster:name}-osd.{osd:uint}.asok'", "/etc/pve/priv/authkey.key",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_DENIED_PATH, "/spec/sources/0/instances/0/glob", "below /etc/pve/priv"},
		{
			"keyring name",
			"'/var/run/ceph/{cluster:name}-osd.{osd:uint}.asok'",
			"'/etc/ceph/{c:name}.client.admin.keyring'",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_DENIED_PATH,
			"/spec/sources/0/instances/0/glob",
			"keyring",
		},
		{
			"placeholder at root",
			"'/var/run/ceph/{cluster:name}-osd.{osd:uint}.asok'",
			"'/{top:name}/ceph-osd.{osd:uint}.asok'",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_DENIED_PATH,
			"/spec/sources/0/instances/0/glob",
			"can reach /proc",
		},
		{"relative glob", "'/var/run/ceph/{cluster:name}-osd.{osd:uint}.asok'", "'run/ceph/x.asok'",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID, "/spec/sources/0/instances/0/glob", "not absolute"},
		{"identity too long", "max_length: 64, from: {bind: counter}", "max_length: 400, from: {bind: counter}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_LIMIT, "/spec/records/0/identity", "within 1024"},
		{
			"sensitive identity",
			"max_length: 64, from: {bind: counter}",
			"max_length: 64, sensitive: true, from: {bind: counter}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
			"/spec/records/0/identity/1",
			"leak through the record ID",
		},
		{
			"unused request",
			"command: perf dump}",
			"command: perf dump}\n    - {name: extra, source: osd, command: version}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_REFERENCE,
			"/spec/requests/1",
			"never used",
		},
		{"fan-out field path", "from: {path: .}", "from: {path: '.{x}'}", pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
			"/spec/records/0/fields/2/from/path", "selects many nodes"},
		{
			"unknown binding",
			"from: {bind: counter}",
			"from: {bind: countr}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_REFERENCE,
			"/spec/records/0/fields/1/from/bind",
			"bindings there",
		},
		{"label missing", "from: {bind: counter}", "from: {label: fsid}", pb.DiagnosticCode_DIAGNOSTIC_CODE_REFERENCE,
			"/spec/records/0/fields/1/from/label", "every glob of the source"},
		{"wasm collector", "platforms: [linux]", "platforms: [linux]\n  collector: {wasm: {module: m.wasm}}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_UNSUPPORTED, "/spec/collector/wasm", "no WebAssembly tier"},
		{"sensitive command needs class",
			"data_class: [read, read_sensitive]\n  requests:\n    - {name: perf, source: osd, command: perf dump}",
			"data_class: [read]\n  requests:\n    - {name: perf, source: osd, command: dump_historic_ops}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID, "/spec/requests/0/command", "add read_sensitive",
		},
		{
			"enum values collide across fields",
			"- {name: value, id: 3, type: uint64, from: {path: .}}",
			"- {name: a_b, id: 3, type: enum, values: [c], from: {path: .x}}\n" +
				"        - {name: a, id: 4, type: enum, values: [b_c], from: {path: .y}}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_DUPLICATE, "/spec/records/0/fields/3/values", "both become A_B_C",
		},
		{"interval below floor", "default: 15s", "default: 1s", pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
			"/spec/interval/default", "below the minimum 5s"},
		{
			"string without max_length",
			"type: string, max_length: 64, from: {bind: group}",
			"type: string, from: {bind: group}",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
			"/spec/records/0/fields/0/max_length",
			"need max_length",
		},
		{"reserved protobuf number", "{name: value, id: 3,", "{name: value, id: 19001,",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID, "/spec/records/0/fields/2/id", "19000 to 19999"},
		{
			"duplicate field number",
			"{name: value, id: 3,",
			"{name: value, id: 2,",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_DUPLICATE,
			"/spec/records/0/fields/2/id",
			"already used by field \"counter\"",
		},
		{"response cap above kind cap", "owners: [ceph]", "owners: [ceph]\n      max_response_bytes: 16MiB",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_LIMIT, "/spec/sources/0/max_response_bytes", "at most 8388608 (8MiB)"},
		{
			"unused source",
			"  requests:",
			"    - name: spare\n      kind: file\n      instances: [{glob: /etc/pve/.vmlist}]\n" +
				"      owners: [root]\n      data_class: [read]\n  requests:",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_REFERENCE,
			"/spec/sources/1",
			"never read by a request",
		},
		{"retired number reused", "identity: [group, counter]", "identity: [group, counter]\n      reserved: [3]",
			pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID, "/spec/records/0/fields/2/id", "reserved for a retired field"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			text := basePolicy()
			if !strings.Contains(text, testCase.old) {
				t.Fatalf("base policy lacks %q", testCase.old)
			}
			found := problems(t, strings.Replace(text, testCase.old, testCase.new, 1))
			for _, problem := range found {
				if problem.Code == testCase.code && problem.Pointer == testCase.pointer &&
					strings.Contains(problem.Message, testCase.message) && problem.Position.Line > 0 {
					return
				}
			}
			var got []string
			for index := range found {
				got = append(got, found[index].String())
			}
			t.Fatalf("want %s at %q containing %q, got:\n%s", testCase.code, testCase.pointer, testCase.message,
				strings.Join(got, "\n"))
		})
	}
}

// TestProblemNamesFileLineAndCorrection pins the author-facing format.
func TestProblemNamesFileLineAndCorrection(t *testing.T) {
	t.Parallel()
	text := strings.Replace(basePolicy(), "kind: ceph_admin_socket", "kind: qmp", 1)
	found := problems(t, text)
	want := `policy.yaml:9:13: /spec/sources/0/kind: "qmp" is not accepted; use one of: ceph_admin_socket, file`
	for index := range found {
		if found[index].String() == want {
			return
		}
	}
	t.Fatalf("missing %q in %v", want, found)
}

// TestNestedUnknownFieldsAreRejected checks a binary policy from a newer
// client: unknown fields anywhere in the tree must fail validation.
func TestNestedUnknownFieldsAreRejected(t *testing.T) {
	t.Parallel()
	document, _, err := yamlload.Policy("policy.yaml", []byte(basePolicy()))
	if err != nil {
		t.Fatal(err)
	}
	field := document.GetSpec().GetRecords()[0].GetFields()[0].ProtoReflect()
	field.SetUnknown(protowire.AppendVarint(protowire.AppendTag(nil, 99, protowire.VarintType), 1))
	_, diagnostics := policy.Compile(document)
	if len(diagnostics) == 0 || diagnostics[0].Code != pb.DiagnosticCode_DIAGNOSTIC_CODE_UNKNOWN_FIELD {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
}
