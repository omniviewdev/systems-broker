package main

import (
	"bytes"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestParseResourceGroupCommand(t *testing.T) {
	t.Parallel()
	parsed, err := parseInvocation(strings.Fields(
		"cgroups watch --root qemu.slice --root lxc --depth 2 --max-groups 64 --fields cpu,io"))
	if err != nil {
		t.Fatal(err)
	}
	request := parsed.request
	groups := request.GetFilter().GetResourceGroups()
	if request.GetProbe() != "resource-groups" || request.GetOperation() != v1.Operation_WATCH ||
		strings.Join(groups.GetRoots(), ",") != "qemu.slice,lxc" || groups.GetDepth() != 2 ||
		groups.GetMaxGroups() != 64 || strings.Join(request.GetFields(), ",") != "cpu,io" {
		t.Fatalf("resource group request: %v", request)
	}
	if _, err = parseInvocation([]string{"processes", "list", "--root", "x"}); err == nil {
		t.Fatal("--root applies only to cgroups")
	}
}

func TestPrintResourceGroupShowsStatesNotZeros(t *testing.T) {
	t.Parallel()
	ok := v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_OK
	disabled := v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_CONTROLLER_DISABLED
	group := &v1.ResourceGroup{
		Ref: &v1.ResourceGroupRef{Path: "qemu.slice/100.scope", ObjectId: 9}, EventsStatus: ok, Populated: new(true),
		Cpu: &v1.ResourceGroupCPU{StatStatus: ok, UsageUsec: new(uint64(5)), ThrottlingStatus: disabled,
			Max: &v1.ResourceGroupLimit{Status: ok, Unlimited: true}},
		Pids: &v1.ResourceGroupPids{CurrentStatus: disabled, Max: &v1.ResourceGroupLimit{Status: disabled}},
	}
	var out bytes.Buffer
	if err := printResourceGroup(&out, group); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"qemu.slice/100.scope", "id=9", "populated=true", "cpu=5 us",
		"throttled=controller-disabled", "cpu.max=max", "pids=controller-disabled"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %q", want, out.String())
		}
	}
}

func TestPrintResourceGroupWithAbsentSections(t *testing.T) {
	t.Parallel()
	denied := v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_PERMISSION_DENIED
	for _, group := range []*v1.ResourceGroup{
		{},
		{Ref: &v1.ResourceGroupRef{Path: "."}, Cpu: &v1.ResourceGroupCPU{}, Memory: &v1.ResourceGroupMemory{},
			Pids: &v1.ResourceGroupPids{}, Io: &v1.ResourceGroupIO{}, Pressure: &v1.ResourceGroupPressure{}},
		{Cpu: &v1.ResourceGroupCPU{StatStatus: denied}, Memory: &v1.ResourceGroupMemory{
			CurrentStatus: denied, EventsStatus: denied, SwapCurrentStatus: denied,
		}, Pids: &v1.ResourceGroupPids{CurrentStatus: denied}},
	} {
		var out bytes.Buffer
		if err := printResourceGroup(&out, group); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrintResourceGroupQuotesHostileNames(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	group := &v1.ResourceGroup{Ref: &v1.ResourceGroupRef{Path: "lxc/101/ns/esc\x1b[2Jx\x1b]0;pwn\x07"}}
	if err := printResourceGroup(&out, group); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(out.String(), "\x1b\x07") ||
		!strings.Contains(out.String(), `"lxc/101/ns/esc\x1b[2Jx\x1b]0;pwn\a"`) {
		t.Fatalf("control codes reached the terminal: %q", out.String())
	}
}
