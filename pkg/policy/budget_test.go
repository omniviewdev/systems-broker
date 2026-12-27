package policy_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

func budgetPolicy(t *testing.T, interval string, requests ...string) string {
	t.Helper()
	var list, fields strings.Builder
	for index, request := range requests {
		fmt.Fprintf(&list, "    - {name: r%d, source: osd, %s}\n", index, request)
		fmt.Fprintf(
			&fields,
			"        - {name: f%d, id: %d, type: string, max_length: 8, from: {request: r%d, path: .v}}\n",
			index,
			index+2,
			index,
		)
	}
	return `apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: budget, version: 1.0.0}
spec:
  platforms: [linux]
  interval: {default: ` + interval + `, min: ` + interval + `}
  sources:
    - name: osd
      kind: ceph_admin_socket
      instances: [{glob: '/var/run/ceph/ceph-osd.{osd:uint}.asok'}]
      owners: [root]
      data_class: [read]
  requests:
` + list.String() + `  records:
    - type: Budget
      foreach: {request: r0, path: .}
      identity: [osd]
      fields:
        - {name: osd, id: 1, type: uint64, from: {label: osd}}
` + fields.String()
}

// TestWarningsNameTheCommandBudget warns when one source needs more than
// half of a socket's 30 commands per minute, with the calculation, and stays
// silent for the Ceph example, per-lifetime requests and repeated commands.
func TestWarningsNameTheCommandBudget(t *testing.T) {
	t.Parallel()
	hostile := make([]string, 0, 15)
	for index := range 15 {
		hostile = append(hostile, fmt.Sprintf("command: perf dump, args: {logger: l%d}", index))
	}
	warnings := compileText(t, "hostile.yaml", budgetPolicy(t, "5s", hostile...)).Warnings()
	if len(warnings) != 1 || warnings[0].Code != pb.DiagnosticCode_DIAGNOSTIC_CODE_COMMAND_BUDGET ||
		warnings[0].Pointer != "/spec/sources/0" {
		t.Fatalf("warnings = %v", warnings)
	}
	for _, want := range []string{"180.0 commands per minute", "perf dump 12.0 every 5s", "30 per minute", "more than half"} {
		if !strings.Contains(warnings[0].Message, want) {
			t.Errorf("warning lacks %q: %s", want, warnings[0].Message)
		}
	}

	for name, text := range map[string]string{
		"two commands every 5 s are 24 per minute": budgetPolicy(t, "5s", "command: status", "command: perf dump"),
		"per-lifetime requests count nothing": budgetPolicy(t, "5s",
			"command: status", "command: version, refresh: per_instance_lifetime",
			"command: perf schema, refresh: per_instance_lifetime"),
		"the same command twice is sent once": budgetPolicy(t, "10s", "command: status", "command: status"),
		"refresh.every lowers the rate": budgetPolicy(t, "5s", "command: status, refresh: {every: 20s}",
			"command: perf dump, refresh: {every: 20s}"),
	} {
		compiled := compileText(t, "budget.yaml", text)
		warned := len(compiled.Warnings()) != 0
		if want := strings.HasPrefix(name, "two"); warned != want {
			t.Errorf("%s: warned = %v, warnings = %v", name, warned, compiled.Warnings())
		}
	}

	example := compileFile(t, filepath.Join(examples, "ceph-osd", "policy.yaml"))
	if exampleWarnings := example.Warnings(); len(exampleWarnings) != 0 {
		t.Fatalf("the Ceph example warns: %v", exampleWarnings)
	}
}
