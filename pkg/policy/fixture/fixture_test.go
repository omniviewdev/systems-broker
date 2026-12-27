package fixture_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/fixture"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

func compileExample(t *testing.T) *policy.Policy {
	t.Helper()
	data, err := os.ReadFile("../../../examples/policies/pve-cluster/policy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	document, _, err := yamlload.Policy("policy.yaml", data)
	if err != nil {
		t.Fatal(err)
	}
	compiled, diagnostics := policy.Compile(document)
	if len(diagnostics) != 0 {
		t.Fatal(diagnostics.Error())
	}
	return compiled
}

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestFixtureProblemsNameTheFix checks that broken fixtures fail with a
// located message that says what to add or remove.
func TestFixtureProblemsNameTheFix(t *testing.T) {
	t.Parallel()
	compiled := compileExample(t)
	vmlist := "  - {source: vmlist, path: /etc/pve/.vmlist, dir: vmlist}\n"
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			name: "missing response",
			files: map[string]string{
				"instances.yaml": "instances:\n  - {source: members, path: /etc/pve/.members, dir: members}\n" + vmlist,
				"members/.keep":  "", "vmlist/vmlist.json": "{}",
			},
			want: `instances.yaml:2:53: /instances/0/dir: members lacks members.json`,
		},
		{
			name: "path outside globs",
			files: map[string]string{
				"instances.yaml":     "instances:\n  - {source: members, path: /etc/pve/members, dir: members}\n" + vmlist,
				"vmlist/vmlist.json": "{}",
			},
			want: `matches no glob of source "members"`,
		},
		{
			name: "unknown error code",
			files: map[string]string{
				"instances.yaml":        "instances:\n  - {source: members, path: /etc/pve/.members, dir: members}\n" + vmlist,
				"members/members.error": "{code: crashed}",
				"vmlist/vmlist.json":    "{}",
			},
			want: `"crashed" is not accepted; use one of: busy, timeout, denied, too_large, unavailable`,
		},
		{
			name: "peer on a file",
			files: map[string]string{
				"instances.yaml": "instances:\n  - {source: members, path: /etc/pve/.members, dir: members, peer: {pid: 1}}\n" +
					vmlist,
				"members/members.json": "{}",
				"vmlist/vmlist.json":   "{}",
			},
			want: "file sources have no peer process; remove peer",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			_, err := fixture.Load(writeFiles(t, testCase.files), compiled)
			loadErr, ok := errors.AsType[*yamlload.Error](err)
			if !ok || !strings.Contains(loadErr.Error(), testCase.want) {
				t.Fatalf("error = %v, want %q", err, testCase.want)
			}
		})
	}
}
