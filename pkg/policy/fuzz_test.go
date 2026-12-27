package policy_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/fixture"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

// FuzzCollect feeds hostile responses to the Ceph example policy. The engine
// must not panic, must stay within its work bound, and every record it emits
// must decode with the synthesized schema.
func FuzzCollect(f *testing.F) {
	base := filepath.Join(examples, "ceph-osd", "fixtures", "osd.0")
	for _, name := range []string{"perf", "ops", "config"} {
		data, err := os.ReadFile(filepath.Join(base, name+".json"))
		if err != nil {
			f.Fatal(err)
		}
		status, err := os.ReadFile(filepath.Join(base, "status.json"))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data, status)
	}
	f.Add([]byte(`{"g":{"c":1e400,"d":"\u0000","e":{"avgtime":"x"}}}`), []byte(`{"cluster_fsid":[]}`))
	text, err := os.ReadFile(filepath.Join(examples, "ceph-osd", "policy.yaml"))
	if err != nil {
		f.Fatal(err)
	}
	document, _, err := yamlload.Policy("policy.yaml", text)
	if err != nil {
		f.Fatal(err)
	}
	compiled, diagnostics := policy.Compile(document)
	if len(diagnostics) != 0 {
		f.Fatal(diagnostics.Error())
	}
	const fields = 47
	f.Fuzz(func(t *testing.T, response, status []byte) {
		sources := &memorySources{
			paths: map[string][]string{"osd": {"/var/run/ceph/ceph-osd.3.asok"}},
			responses: map[string][]byte{
				"version": status, "status": status, "perf": response, "schema": response, "ops": response,
				"config": response,
			},
		}
		result, collectErr := compiled.Collect(context.Background(), sources, grant(true))
		if collectErr != nil {
			t.Fatal(collectErr)
		}
		if bound := 4 * (result.Nodes + 1) * (fields + 1); result.Work > bound {
			t.Fatalf("work %d exceeds %d", result.Work, bound)
		}
		if _, renderErr := fixture.Render(compiled, result); renderErr != nil {
			t.Fatal(renderErr)
		}
	})
}
