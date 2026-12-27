package yamlload_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

const sample = `apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: sample, version: 1.0.0}
spec:
  platforms: [linux]
  collector: rules
  interval: {default: 1m30s}
  sources:
    - name: f
      kind: file
      instances: [{glob: /etc/pve/.members}]
      owners: [root, "uid:33"]
      max_response_bytes: 256KiB
      data_class: [read]
  requests:
    - {name: f, source: f, refresh: per_instance_lifetime}
`

func TestShorthandsConvert(t *testing.T) {
	t.Parallel()
	document, _, err := yamlload.Policy("sample.yaml", []byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	spec := document.GetSpec()
	switch {
	case spec.GetCollector().GetRules() == nil:
		t.Fatal("collector: rules did not select the rules tier")
	case spec.GetInterval().GetDefault().AsDuration().Seconds() != 90:
		t.Fatalf("interval = %v", spec.GetInterval().GetDefault().AsDuration())
	case spec.GetSources()[0].GetMaxResponseBytes() != 256<<10:
		t.Fatalf("size = %d", spec.GetSources()[0].GetMaxResponseBytes())
	case spec.GetSources()[0].GetKind() != pb.SourceKind_SOURCE_KIND_FILE:
		t.Fatal("kind not converted")
	case spec.GetRequests()[0].GetRefresh().GetPerInstanceLifetime() == nil:
		t.Fatal("refresh shorthand not converted")
	case spec.GetSources()[0].GetOwners()[1] != "uid:33":
		t.Fatal("quoted owner not kept")
	}
}

// TestJSONAndYAMLAgree checks that JSON input, a YAML subset, yields the same message.
func TestJSONAndYAMLAgree(t *testing.T) {
	t.Parallel()
	fromYAML, _, err := yamlload.Policy("sample.yaml", []byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	asJSON := `{"apiVersion": "broker.omniview.dev/v1alpha1", "kind": "CollectionPolicy",
	 "metadata": {"name": "sample", "version": "1.0.0"},
	 "spec": {"platforms": ["linux"], "collector": "rules", "interval": {"default": "1m30s"},
	  "sources": [{"name": "f", "kind": "file", "instances": [{"glob": "/etc/pve/.members"}],
	   "owners": ["root", "uid:33"], "max_response_bytes": "256KiB", "data_class": ["read"]}],
	  "requests": [{"name": "f", "source": "f", "refresh": "per_instance_lifetime"}]}}`
	fromJSON, _, err := yamlload.Policy("sample.json", []byte(asJSON))
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(fromYAML, fromJSON) {
		t.Fatalf("YAML and JSON differ:\n%v\n%v", fromYAML, fromJSON)
	}
}

func TestStructuralLimits(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"deep nesting":   "a: " + strings.Repeat("[", 40) + strings.Repeat("]", 40),
		"too large":      "kind: " + strings.Repeat("x", yamlload.MaxInputBytes),
		"empty":          "",
		"not a map":      "- a\n- b\n",
		"syntax":         "kind: [unclosed\n",
		"billion laughs": "a: &a [x, x]\nb: &b [*a, *a]\nc: &c [*b, *b]\n",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, err := yamlload.Policy("p.yaml", []byte(text))
			var loadErr *yamlload.Error
			if !errors.As(err, &loadErr) || len(loadErr.Problems) == 0 || loadErr.Problems[0].Position.Line < 1 {
				t.Fatalf("want located problems, got %v", err)
			}
		})
	}
}

func TestJSONSchemaDescribesTheYAMLForm(t *testing.T) {
	t.Parallel()
	encoded, err := yamlload.JSONSchema(&pb.CollectionPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Defs map[string]json.RawMessage `json:"$defs"`
	}
	if decodeErr := json.Unmarshal(encoded, &schema); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	root := string(schema.Defs["broker.policy.v1alpha1.CollectionPolicy"])
	source := string(schema.Defs["broker.policy.v1alpha1.Source"])
	collector := string(schema.Defs["broker.policy.v1alpha1.Collector"])
	from := string(schema.Defs["broker.policy.v1alpha1.FieldSource"])
	for _, want := range []struct{ in, text string }{
		{root, `"apiVersion"`}, {source, `"ceph_admin_socket"`}, {source, `"max_response_bytes"`},
		{source, `"additionalProperties": false`}, {collector, `"rules"`},
		{root, `"required": [`}, {from, `"not"`},
	} {
		if !strings.Contains(want.in, want.text) {
			t.Fatalf("schema lacks %s", want.text)
		}
	}
}

// FuzzPolicy checks that arbitrary input never panics the loader or the
// validator, and that every accepted document survives a protobuf round trip.
func FuzzPolicy(f *testing.F) {
	f.Add([]byte(sample))
	f.Add([]byte("a: &x [1]\nb: *x\n"))
	f.Add([]byte(`{"apiVersion": 1, "spec": {"sources": [{"instances": [{"glob": "/{a:name}"}]}]}}`))
	f.Add([]byte("kind: !!binary aGk=\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		document, positions, err := yamlload.Policy("fuzz.yaml", data)
		if err != nil {
			if _, ok := errors.AsType[*yamlload.Error](err); !ok {
				t.Fatalf("unexpected error type %T", err)
			}
			return
		}
		_, diagnostics := policy.Compile(document)
		for _, diagnostic := range diagnostics {
			if positions.Lookup(diagnostic.Pointer).Line < 1 {
				t.Fatalf("diagnostic %q has no position", diagnostic.Pointer)
			}
		}
		encoded, err := proto.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		decoded := &pb.CollectionPolicy{}
		if decodeErr := proto.Unmarshal(encoded, decoded); decodeErr != nil || !proto.Equal(decoded, document) {
			t.Fatalf("round trip failed: %v", decodeErr)
		}
	})
}
