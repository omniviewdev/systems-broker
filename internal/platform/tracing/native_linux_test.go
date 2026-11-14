//go:build linux && (amd64 || arm64)

package tracing //nolint:testpackage // Tests inspect private CO-RE object, map ABI, and native error contracts.

import (
	"bytes"
	"debug/elf"
	"errors"
	"strings"
	"testing"

	"github.com/cilium/ebpf"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestEmbeddedObjectContainsRealCOREPrograms(t *testing.T) {
	t.Parallel()
	if len(lifecycleObject) < 1024 || len(lifecycleObject) > 1<<20 {
		t.Fatalf("unexpected embedded object size: %d", len(lifecycleObject))
	}
	object, err := elf.NewFile(bytes.NewReader(lifecycleObject))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := object.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	if object.Machine != elf.EM_BPF || object.ByteOrder.String() != "LittleEndian" {
		t.Fatalf("not a little-endian BPF ELF: %v, %v", object.Machine, object.ByteOrder)
	}
	assertCORESections(t, object)
	for _, id := range []string{processID, networkID} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			assertObjectSpec(t, id)
		})
	}
}

func assertObjectSpec(t *testing.T, id string) {
	t.Helper()
	spec, err := objectSpec(id)
	if err != nil {
		t.Fatal(err)
	}
	for name, program := range spec.Programs {
		if program.License != "Dual MIT/GPL" {
			t.Fatalf("embedded program %s has unexpected license %q", name, program.License)
		}
	}
	assertNativeMapABI(t, spec)
	if id == processID {
		if len(spec.Programs) != 3 || spec.Maps["owners"] != nil || spec.Maps["connection_ids"] != nil {
			t.Fatal("process tracing unnecessarily loads network resources")
		}
		fork, ok := spec.Programs["process_fork"]
		if !ok || fork.Type != ebpf.RawTracepoint {
			t.Fatal("process creation requires a real raw-tracepoint program")
		}
		return
	}
	assertNetworkObject(t, spec)
}

func assertCORESections(t *testing.T, object *elf.File) {
	t.Helper()
	sections := []string{
		".BTF", ".BTF.ext",
		"raw_tracepoint/sched_process_fork", "raw_tracepoint/sched_process_exec",
		"raw_tracepoint/sched_process_exit",
		"raw_tracepoint/inet_sock_set_state",
		"fentry/tcp_v4_connect", "fexit/tcp_v4_connect",
		"fentry/tcp_v6_connect", "fexit/tcp_v6_connect",
	}
	for _, name := range sections {
		if section := object.Section(name); section == nil || section.Size == 0 {
			t.Fatalf("missing real object section %s", name)
		}
	}
}

func assertNativeMapABI(t *testing.T, spec *ebpf.CollectionSpec) {
	t.Helper()
	events, config, stats := spec.Maps["events"], spec.Maps["config"], spec.Maps["stats"]
	if events == nil || config == nil || stats == nil {
		t.Fatal("required event, filter, or counter map is absent")
	}
	if events.Type != ebpf.RingBuf || events.MaxEntries != ringBytes ||
		config.Type != ebpf.Array || config.MaxEntries != 1 || config.KeySize != 4 || config.ValueSize != 32 ||
		stats.Type != ebpf.PerCPUArray || stats.MaxEntries != 1 || stats.KeySize != 4 || stats.ValueSize != 48 {
		t.Fatal("map ABI/bounds do not match native decoder")
	}
}

func assertNetworkObject(t *testing.T, spec *ebpf.CollectionSpec) {
	t.Helper()
	owners, connectionIDs := spec.Maps["owners"], spec.Maps["connection_ids"]
	if owners == nil || connectionIDs == nil {
		t.Fatal("network ownership maps are absent")
	}
	if len(spec.Programs) != 5 || owners.Type != ebpf.Hash || owners.MaxEntries != maxTrackedConnections ||
		owners.ValueSize != 64 || owners.KeySize != 8 || connectionIDs.Type != ebpf.Array ||
		connectionIDs.MaxEntries != 1 || connectionIDs.KeySize != 4 || connectionIDs.ValueSize != 8 {
		t.Fatal("network tracking maps are not explicitly bounded/non-evicting")
	}
	for name, program := range spec.Programs {
		if strings.Contains(name, "_enter") &&
			(program.Type != ebpf.Tracing || program.AttachType != ebpf.AttachTraceFEntry) {
			t.Fatalf("wrong fentry metadata: %s", name)
		}
		if strings.Contains(name, "_exit") &&
			(program.Type != ebpf.Tracing || program.AttachType != ebpf.AttachTraceFExit) {
			t.Fatalf("wrong fexit metadata: %s", name)
		}
	}
}

func TestNativeFailuresPreservePermissionAndResourceMeaning(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want v1.Code
	}{
		{unix.EPERM, v1.Code_PERMISSION_DENIED}, {unix.EACCES, v1.Code_PERMISSION_DENIED},
		{ebpf.ErrNotSupported, v1.Code_UNSUPPORTED}, {unix.ENOSYS, v1.Code_UNSUPPORTED},
		{unix.ENOMEM, v1.Code_RESOURCE_EXHAUSTED}, {unix.ENOSPC, v1.Code_RESOURCE_EXHAUSTED},
		{unix.EMFILE, v1.Code_RESOURCE_EXHAUSTED}, {unix.EINVAL, v1.Code_INTERNAL},
	}
	for _, tc := range cases {
		var status *extension.Error
		if err := nativeError("load", tc.err); !errors.As(err, &status) || status.Code != tc.want {
			t.Fatalf("%v mapped to %v", tc.err, err)
		}
	}
	var status *extension.Error
	err := nativeError("load", errors.New(strings.Repeat("x", 2000)+"\nprivate kernel log"))
	if !errors.As(err, &status) || len(status.Message) > 700 || strings.Contains(status.Message, "\n") {
		t.Fatalf("unbounded native error: %v", err)
	}
}

func TestTaskPolicyDoesNotAssumeRootOrSeccompSemantics(t *testing.T) {
	t.Parallel()
	caps, seccomp, capsKnown, seccompKnown := parseTaskPolicy(
		[]byte("Uid:\t0\t0\t0\t0\nCapEff:\t0000000000000000\nSeccomp:\t2\n"),
	)
	if !capsKnown || !seccompKnown || caps != 0 || seccomp != 2 || tracingCaps(caps) {
		t.Fatal("UID 0 incorrectly implied tracing permission")
	}
	if !tracingCaps(uint64(1)<<21) || !tracingCaps(uint64(1)<<38|uint64(1)<<39) || tracingCaps(uint64(1)<<39) ||
		tracingCaps(uint64(1)<<38) {
		t.Fatal("tracing effective-capability rule is incorrect")
	}
	_, _, capsKnown, seccompKnown = parseTaskPolicy([]byte("CapEff: invalid\nSeccomp: 19\n"))
	if capsKnown || seccompKnown {
		t.Fatal("malformed policy data was treated as known")
	}
}

func TestPIDNamespaceContractRejectsContainerLocalIDs(t *testing.T) {
	t.Parallel()
	for _, namespace := range []string{initialPIDNamespace, "pid:[4026533000]", "", "net:[4026531836]"} {
		t.Run(namespace, func(t *testing.T) {
			t.Parallel()
			err := validatePIDNamespace(namespace)
			if namespace == initialPIDNamespace {
				if err != nil {
					t.Fatalf("initial PID namespace rejected: %v", err)
				}
				return
			}
			status, ok := errors.AsType[*extension.Error](err)
			if !ok || status.Code != v1.Code_UNSUPPORTED || !strings.Contains(status.Message, "initial PID namespace") {
				t.Fatalf("container or unknown PID namespace accepted: %q %v", namespace, err)
			}
		})
	}
}
