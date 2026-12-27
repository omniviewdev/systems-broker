package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const examplePolicies = "../../examples/policies"

func TestPolicyValidateReportsPositions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	broken := filepath.Join(dir, "broken.yaml")
	text, err := os.ReadFile(filepath.Join(examplePolicies, "pve-cluster", "policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	text = bytes.Replace(text, []byte("glob: /etc/pve/.members"), []byte("glob: /etc/pve/priv/authkey.key"), 1)
	if writeErr := os.WriteFile(broken, text, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	var out, diagnostics bytes.Buffer
	err = runPolicy(context.Background(), []string{"validate", broken}, &out, &diagnostics)
	if !errors.Is(err, errPolicyInvalid) {
		t.Fatalf("error = %v", err)
	}
	want := broken + ":16:26: /spec/sources/0/instances/0/glob: the engine never reads"
	if !strings.HasPrefix(diagnostics.String(), want) {
		t.Fatalf("diagnostics = %q, want prefix %q", diagnostics.String(), want)
	}
	out.Reset()
	err = runPolicy(context.Background(), []string{"validate", broken, "--format", "json"}, &out, &diagnostics)
	if !errors.Is(err, errPolicyInvalid) {
		t.Fatalf("error = %v", err)
	}
	var reports []validationReport
	if decodeErr := json.Unmarshal(out.Bytes(), &reports); decodeErr != nil || len(reports) != 1 ||
		reports[0].Problems[0].Code != "denied_path" || reports[0].Problems[0].Line != 16 {
		t.Fatalf("json report = %s (%v)", out.String(), decodeErr)
	}
}

// TestPolicyValidateWarnsAboutTheCommandBudget keeps a policy that needs
// more than half of a socket's command budget valid, and tells where and how
// much, in text and in JSON.
func TestPolicyValidateWarnsAboutTheCommandBudget(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(filepath.Join(examplePolicies, "ceph-osd", "policy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	fast := bytes.Replace(text, []byte("min: 10s}"), []byte("min: 5s}"), 1)
	fast = bytes.Replace(fast, []byte("command: perf dump, refresh: {every: 20s}"), []byte("command: perf dump"), 1)
	file := filepath.Join(t.TempDir(), "fast.yaml")
	if writeErr := os.WriteFile(file, fast, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	var out, diagnostics bytes.Buffer
	if err = runPolicy(context.Background(), []string{"validate", file}, &out, &diagnostics); err != nil {
		t.Fatalf("a warning failed the command: %v", err)
	}
	for _, want := range []string{file + ":", "warning: ", "26.5 commands per minute", "30 per minute"} {
		if !strings.Contains(diagnostics.String()+out.String(), want) {
			t.Errorf("output lacks %q: %q %q", want, diagnostics.String(), out.String())
		}
	}
	out.Reset()
	if err = runPolicy(
		context.Background(),
		[]string{"validate", file, "--format", "json"},
		&out,
		&diagnostics,
	); err != nil {
		t.Fatal(err)
	}
	var reports []validationReport
	if decodeErr := json.Unmarshal(out.Bytes(), &reports); decodeErr != nil || len(reports) != 1 || !reports[0].Valid ||
		len(reports[0].Warnings) != 1 || reports[0].Warnings[0].Code != "command_budget" {
		t.Fatalf("json report = %s (%v)", out.String(), decodeErr)
	}
}

func TestPolicyTestComparesGolden(t *testing.T) {
	t.Parallel()
	base := filepath.Join(examplePolicies, "pve-cluster")
	var out, diagnostics bytes.Buffer
	args := []string{
		"test", filepath.Join(base, "policy.yaml"), "--fixtures", filepath.Join(base, "fixtures"),
		"--golden", filepath.Join(base, "golden.json"),
	}
	if err := runPolicy(context.Background(), args, &out, &diagnostics); err != nil {
		t.Fatalf("%v\n%s", err, diagnostics.String())
	}
	changed := filepath.Join(t.TempDir(), "golden.json")
	if err := os.WriteFile(changed, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args[len(args)-1] = changed
	if err := runPolicy(context.Background(), args, &out, &diagnostics); !errors.Is(err, errGoldenDiffers) {
		t.Fatalf("error = %v", err)
	}
}

func TestPolicySchemaIsJSON(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if err := runPolicy(context.Background(), []string{"schema"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(out.Bytes()) {
		t.Fatal("schema is not JSON")
	}
}

// TestPolicyProblemsCannotDriveTheTerminal puts terminal escapes into a key.
// The printed problem shows them escaped.
func TestPolicyProblemsCannotDriveTheTerminal(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "hostile.yaml")
	text := "apiVersion: broker.omniview.dev/v1alpha1\nkind: CollectionPolicy\n\"\\e]0;pwned\\a\\e[31mRED\\u202e\": 1\n"
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	if err := runPolicy(context.Background(), []string{"validate", file}, &out, &diagnostics); !errors.Is(err,
		errPolicyInvalid) {
		t.Fatalf("error = %v", err)
	}
	printed := diagnostics.String()
	if strings.ContainsAny(printed, "\x1b\a\u202e") || !strings.Contains(printed, `\x1b]0;pwned`) {
		t.Fatalf("diagnostics carry raw control characters: %q", printed)
	}
}

// TestPolicyTestFailsOnPartialResults replays fixtures without a golden file:
// a partial collection is a problem.
func TestPolicyTestFailsOnPartialResults(t *testing.T) {
	t.Parallel()
	base := filepath.Join(examplePolicies, "pve-cluster")
	fixtures := t.TempDir()
	if err := os.CopyFS(fixtures, os.DirFS(filepath.Join(base, "fixtures"))); err != nil {
		t.Fatal(err)
	}
	entries, err := filepath.Glob(filepath.Join(fixtures, "*", "*.json"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("no fixture responses: %v", err)
	}
	if err = os.WriteFile(entries[0], []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	args := []string{"test", filepath.Join(base, "policy.yaml"), "--fixtures", fixtures}
	if err = runPolicy(context.Background(), args, &out, &diagnostics); !errors.Is(err, errPolicyPartial) {
		t.Fatalf("error = %v\n%s", err, out.String())
	}
}
