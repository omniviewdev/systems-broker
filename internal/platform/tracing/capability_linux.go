//go:build linux && (amd64 || arm64)

package tracing

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/cilium/ebpf/btf"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxKernelBTFBytes   = 64 << 20
	maxNativeTextBytes  = 1024
	maxTaskStatusBytes  = 64 << 10
	kernelReleaseParts  = 3
	kernelVersionFields = 2
	minimumKernelMajor  = 5
	minimumKernelMinor  = 12
	seccompDisabled     = 0
	seccompStrict       = 1
	seccompFilter       = 2
	// Linux reserves PROC_PID_INIT_INO for the initial PID namespace.
	// Unknown namespace identifiers fail closed rather than reinterpret PID filters.
	initialPIDNamespace = "pid:[4026531836]"
)

// readSmall bounds even unusual procfs/securityfs mounts. Capability discovery
// never invokes BPF, perf_event_open, or an attach operation.
func readSmall(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(f, limit+1))
	if readCloseErr := errors.Join(readErr, f.Close()); readCloseErr != nil {
		return nil, readCloseErr
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("native metadata exceeds %d bytes", limit)
	}
	return data, nil
}

func parseTaskPolicy(status []byte) (uint64, int, bool, bool) {
	var caps uint64
	var seccomp int
	var knownCaps, knownSeccomp bool
	for line := range strings.SplitSeq(string(status), "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "CapEff":
			parsed, err := strconv.ParseUint(value, 16, 64)
			if err == nil {
				caps, knownCaps = parsed, true
			}
		case "Seccomp":
			parsed, err := strconv.Atoi(value)
			if err == nil && parsed >= seccompDisabled && parsed <= seccompFilter {
				seccomp, knownSeccomp = parsed, true
			}
		}
	}
	return caps, seccomp, knownCaps, knownSeccomp
}

func tracingCaps(caps uint64) bool {
	const sysAdmin = uint64(1) << 21
	const perfmon = uint64(1) << 38
	const bpf = uint64(1) << 39
	return caps&sysAdmin != 0 || caps&(bpf|perfmon) == bpf|perfmon
}

func nativeCapability(ctx context.Context, p *probe) *v1.Capability {
	c := &v1.Capability{
		Descriptor_: p.Descriptor(),
		Status:      v1.CapabilityStatus_DEGRADED,
		Source:      tracingSource,
		Reason:      "Passive requirements checked; BPF feature and attach compatibility remain unverified until explicit WATCH",
		Requirements: []string{
			"Linux >= 5.12; kernel BTF; ring buffer and raw tracepoint programs",
			"Initial PID namespace; PID filters use initial-namespace IDs, not container-local IDs",
			"CAP_BPF plus CAP_PERFMON, or legacy CAP_SYS_ADMIN",
			"Seccomp, LSM, lockdown, and container policy must allow BPF tracing",
		},
		Remediation: "Use " + p.fallback() + " without advanced tracing; never elevate automatically",
	}
	if p.id == networkID {
		c.Requirements = append(
			c.GetRequirements(),
			"BTF functions tcp_v4_connect and tcp_v6_connect, fentry/fexit trampolines, inet_sock_set_state",
		)
	} else {
		c.Requirements = append(
			c.GetRequirements(),
			"sched_process_fork, sched_process_exec, and sched_process_exit raw tracepoints",
		)
	}
	if err := ctx.Err(); err != nil {
		c.Status, c.Reason = v1.CapabilityStatus_FAILED, err.Error()
		return c
	}
	if err := verifyPIDNamespace(); err != nil {
		c.Status, c.Reason = v1.CapabilityStatus_UNSUPPORTED_KERNEL, err.Error()
		return c
	}
	if !checkKernelRelease(c) || !checkKernelBTF(c) || !checkTaskPolicy(c) || !checkLockdown(c) {
		return c
	}
	if p.id == networkID && !p.checkNetworkHooks(ctx, c) {
		return c
	}
	checkTracefsHooks(p.id, c)
	return c
}

func verifyPIDNamespace() error {
	namespace, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return extension.Status(
			v1.Code_UNSUPPORTED,
			"native lifecycle tracing requires a verifiable initial PID namespace; namespace inspection failed: %v",
			err,
		)
	}
	return validatePIDNamespace(namespace)
}

func validatePIDNamespace(namespace string) error {
	if namespace == initialPIDNamespace {
		return nil
	}
	return extension.Status(
		v1.Code_UNSUPPORTED,
		"native lifecycle tracing outside the initial PID namespace is unsupported; "+
			"PID filters and events use initial-namespace IDs, never container-local /proc IDs; use snapshot fallback",
	)
}

func checkKernelRelease(c *v1.Capability) bool {
	release, err := readSmall("/proc/sys/kernel/osrelease", maxNativeTextBytes)
	if err != nil {
		return true
	}
	fields := strings.SplitN(strings.TrimSpace(string(release)), ".", kernelReleaseParts)
	if len(fields) < kernelVersionFields {
		return true
	}
	major, majorErr := strconv.Atoi(fields[0])
	minor, minorErr := strconv.Atoi(fields[1])
	if majorErr == nil && minorErr == nil &&
		(major < minimumKernelMajor || major == minimumKernelMajor && minor < minimumKernelMinor) {
		c.Status = v1.CapabilityStatus_UNSUPPORTED_KERNEL
		c.Reason = "Required ring-buffer and atomic tracing ABI needs Linux >= 5.12"
		return false
	}
	return true
}

func checkKernelBTF(c *v1.Capability) bool {
	info, err := os.Stat("/sys/kernel/btf/vmlinux")
	if err != nil {
		switch {
		case os.IsPermission(err):
			c.Status = v1.CapabilityStatus_CAP_PERMISSION_DENIED
		case os.IsNotExist(err):
			c.Status = v1.CapabilityStatus_UNSUPPORTED_KERNEL
		default:
			c.Status = v1.CapabilityStatus_FAILED
		}
		c.Reason = "Kernel BTF /sys/kernel/btf/vmlinux is not accessible"
		return false
	}
	if info.Size() <= 0 || info.Size() > maxKernelBTFBytes || !info.Mode().IsRegular() {
		c.Status = v1.CapabilityStatus_RESOURCE_LIMIT
		c.Reason = "Kernel BTF is outside the bounded 64 MiB regular-file policy"
		return false
	}
	return true
}

func checkTaskPolicy(c *v1.Capability) bool {
	data, err := readSmall("/proc/self/status", maxTaskStatusBytes)
	if err != nil {
		c.Requirements = append(
			c.GetRequirements(),
			"Task capability/seccomp metadata is unreadable; permissions remain unknown",
		)
		return true
	}
	caps, seccomp, knownCaps, knownSeccomp := parseTaskPolicy(data)
	if knownSeccomp && seccomp == seccompStrict {
		c.Status = v1.CapabilityStatus_CAP_POLICY_DENIED
		c.Reason = "Strict seccomp mode forbids required BPF tracing syscalls"
		return false
	}
	if knownCaps && !tracingCaps(caps) {
		c.Status = v1.CapabilityStatus_CAP_PERMISSION_DENIED
		c.Reason = "Effective capabilities lack CAP_BPF plus CAP_PERFMON (or legacy CAP_SYS_ADMIN); UID 0 alone is insufficient"
		return false
	}
	switch {
	case !knownCaps || !knownSeccomp:
		c.Requirements = append(
			c.GetRequirements(),
			"Task capability/seccomp metadata was incomplete; permission checks remain unknown",
		)
	case seccomp == seccompFilter:
		c.Requirements = append(
			c.GetRequirements(),
			"A seccomp filter is active; its BPF/perf decisions cannot be inferred from mode 2",
		)
	}
	return true
}

func checkLockdown(c *v1.Capability) bool {
	lockdown, err := readSmall("/sys/kernel/security/lockdown", maxNativeTextBytes)
	if err != nil {
		if !os.IsNotExist(err) {
			c.Requirements = append(c.GetRequirements(), "Lockdown state is unreadable; kernel policy remains unknown")
		}
		return true
	}
	text := string(lockdown)
	switch {
	case strings.Contains(text, "[confidentiality]"):
		c.Status = v1.CapabilityStatus_CAP_POLICY_DENIED
		c.Reason = "Kernel confidentiality lockdown forbids the required kernel-read tracing helpers"
		return false
	case strings.Contains(text, "[integrity]"):
		c.Requirements = append(
			c.GetRequirements(),
			"Kernel integrity lockdown is active; actual program policy remains unverified",
		)
	}
	return true
}

func (p *probe) checkNetworkHooks(ctx context.Context, c *v1.Capability) bool {
	types, err := p.native.loadKernelTypes(ctx)
	if err != nil {
		c.Status, c.Reason = v1.CapabilityStatus_FAILED, "Kernel BTF hook inspection failed: "+err.Error()
		return false
	}
	for _, name := range []string{"tcp_v4_connect", "tcp_v6_connect"} {
		var fn *btf.Func
		if lookupErr := types.TypeByName(name, &fn); lookupErr != nil {
			c.Status, c.Reason = v1.CapabilityStatus_UNSUPPORTED_KERNEL, "Required BTF hook is absent: "+name
			return false
		}
	}
	return true
}

func checkTracefsHooks(id string, c *v1.Capability) {
	hooks := []string{"sched/sched_process_fork", "sched/sched_process_exec", "sched/sched_process_exit"}
	if id == networkID {
		hooks = []string{"sock/inet_sock_set_state"}
	}
	for _, hook := range hooks {
		if !tracefsHookVisible(hook) {
			// Unmounted tracefs does not imply an absent raw tracepoint.
			c.Requirements = append(
				c.GetRequirements(),
				"Hook visibility unavailable: "+hook+"; explicit attach must verify support",
			)
		}
	}
}

func tracefsHookVisible(hook string) bool {
	for _, root := range []string{"/sys/kernel/tracing/events/", "/sys/kernel/debug/tracing/events/"} {
		if _, err := os.Stat(root + hook + "/id"); err == nil {
			return true
		}
	}
	return false
}
