package policy_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/policy/fixture"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

const examples = "../../examples/policies"

func compileFile(t *testing.T, file string) *policy.Policy {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return compileText(t, file, string(data))
}

func compileText(t *testing.T, file, text string) *policy.Policy {
	t.Helper()
	document, positions, err := yamlload.Policy(file, []byte(text))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	compiled, diagnostics := policy.Compile(document)
	if len(diagnostics) != 0 {
		lines := make([]string, 0, len(diagnostics))
		for _, diagnostic := range diagnostics {
			problem := positions.Locate(diagnostic)
			lines = append(lines, problem.String())
		}
		t.Fatalf("compile:\n%s", strings.Join(lines, "\n"))
	}
	return compiled
}

func grant(sensitive bool) *policy.Options {
	classes := []pb.DataClass{pb.DataClass_DATA_CLASS_READ}
	if sensitive {
		classes = append(classes, pb.DataClass_DATA_CLASS_READ_SENSITIVE)
	}
	return &policy.Options{Classes: classes}
}

// TestExamplesMatchGolden replays both documented examples against their
// hand-made fixtures, with and without the sensitive opt-in.
func TestExamplesMatchGolden(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		dir       string
		golden    string
		sensitive bool
	}{
		{name: "ceph osd without opt-in", dir: "ceph-osd", golden: "golden.json"},
		{name: "ceph osd with opt-in", dir: "ceph-osd", golden: "golden-sensitive.json", sensitive: true},
		{name: "proxmox cluster files", dir: "pve-cluster", golden: "golden.json"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			base := filepath.Join(examples, testCase.dir)
			compiled := compileFile(t, filepath.Join(base, "policy.yaml"))
			sources, err := fixture.Load(filepath.Join(base, "fixtures"), compiled)
			if err != nil {
				t.Fatal(err)
			}
			result, err := compiled.Collect(context.Background(), sources, grant(testCase.sensitive))
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := fixture.Render(compiled, result)
			if err != nil {
				t.Fatal(err)
			}
			expected, err := os.ReadFile(filepath.Join(base, testCase.golden))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(expected, rendered) {
				t.Fatalf("output differs from %s:\n%s", testCase.golden, rendered)
			}
		})
	}
}

// TestSensitiveDataNeedsOptIn checks that no sensitive request is sent and no
// sensitive value or secret option appears without the opt-in, and that
// secret options stay masked with it.
func TestSensitiveDataNeedsOptIn(t *testing.T) {
	t.Parallel()
	base := filepath.Join(examples, "ceph-osd")
	compiled := compileFile(t, filepath.Join(base, "policy.yaml"))
	sources, err := fixture.Load(filepath.Join(base, "fixtures"), compiled)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &recordingSources{Sources: sources}
	result, err := compiled.Collect(context.Background(), recorder, grant(false))
	if err != nil {
		t.Fatal(err)
	}
	for _, sent := range recorder.sent {
		if sent == "dump_historic_ops" || sent == "config diff" {
			t.Fatalf("sensitive command %q was sent without the opt-in", sent)
		}
	}
	rendered, err := fixture.Render(compiled, result)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"rbd_data", "AQBmZXhh", "do-not-show", "osd_memory_target"} {
		if bytes.Contains(rendered, []byte(secret)) {
			t.Fatalf("output contains %q without the opt-in", secret)
		}
	}
	result, err = compiled.Collect(context.Background(), sources, grant(true))
	if err != nil {
		t.Fatal(err)
	}
	rendered, err = fixture.Render(compiled, result)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"AQBmZXhh", "do-not-show", `"key"`, "rgw_s3_auth_secret"} {
		if bytes.Contains(rendered, []byte(secret)) {
			t.Fatalf("masked option leaked %q", secret)
		}
	}
	if !bytes.Contains(rendered, []byte("osd_memory_target")) {
		t.Fatal("ordinary option missing with the opt-in")
	}
}

type recordingSources struct {
	*fixture.Sources

	mu   sync.Mutex
	sent []string
}

func (r *recordingSources) Fetch(ctx context.Context, request *policy.Request, instance *policy.Instance) ([]byte,
	error,
) {
	r.mu.Lock()
	r.sent = append(r.sent, request.Command())
	r.mu.Unlock()
	return r.Sources.Fetch(ctx, request, instance)
}

// TestRequestBytesComeFromTheCatalog checks the exact admin socket request.
func TestRequestBytesComeFromTheCatalog(t *testing.T) {
	t.Parallel()
	compiled := compileText(t, "p.yaml", minimalPolicy(
		`{name: perf, source: osd, command: perf dump, args: {logger: osd, counter: op_latency}}`, perfRecord))
	want := "{\"counter\":\"op_latency\",\"format\":\"json\",\"logger\":\"osd\",\"prefix\":\"perf dump\"}\x00"
	if got := string(compiled.Requests()[0].Bytes()); got != want {
		t.Fatalf("request bytes = %q, want %q", got, want)
	}
}

// TestCatalogCitations checks that every catalog entry cites its
// registration line, pinned to a release tag.
func TestCatalogCitations(t *testing.T) {
	t.Parallel()
	for _, entry := range policy.Catalog() {
		if len(entry.Proof) < 2 || len(entry.CheckedVersions) == 0 {
			t.Fatalf("%q lacks a registration and a handler citation", entry.Command)
		}
		if !strings.Contains(entry.Proof[0].Text, `"`+entry.Command) {
			t.Fatalf("%q: first citation %q does not register the command", entry.Command, entry.Proof[0].Text)
		}
		for _, citation := range entry.Proof {
			if citation.Line <= 0 || !strings.HasPrefix(citation.Tag, "v") || citation.Text == "" ||
				citation.Why == "" {
				t.Fatalf("%q: incomplete citation %+v", entry.Command, citation)
			}
		}
		for _, mutating := range []string{"injectargs", "config set", "config unset", "perf reset", "log", "bench",
			"compact", "heap", "flush_journal", "scrub"} {
			if strings.HasPrefix(entry.Command, mutating) {
				t.Fatalf("catalog contains mutating command %q", entry.Command)
			}
		}
	}
}

// TestConcurrentCollections shares one compiled policy between collections.
func TestConcurrentCollections(t *testing.T) {
	t.Parallel()
	base := filepath.Join(examples, "ceph-osd")
	compiled := compileFile(t, filepath.Join(base, "policy.yaml"))
	sources, err := fixture.Load(filepath.Join(base, "fixtures"), compiled)
	if err != nil {
		t.Fatal(err)
	}
	const collections = 4
	results := make(chan []byte, collections)
	for range collections {
		go func() {
			result, collectErr := compiled.Collect(context.Background(), sources, grant(true))
			if collectErr != nil {
				results <- nil
				return
			}
			rendered, renderErr := fixture.Render(compiled, result)
			if renderErr != nil {
				rendered = nil
			}
			results <- rendered
		}()
	}
	first := <-results
	for range collections - 1 {
		if next := <-results; first == nil || !bytes.Equal(first, next) {
			t.Fatal("concurrent collections disagree")
		}
	}
}
