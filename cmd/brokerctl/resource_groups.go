package main

import (
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxcgroup"
)

const resourceGroupOK = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_OK

// resourceGroupFlags selects cgroup v2 roots for the resource-groups probe.
func resourceGroupFlags(flags *flag.FlagSet, selectors *requestFlags) {
	flags.Func("root", "cgroup v2 root relative to /sys/fs/cgroup (repeatable; \".\" is the mounted root)",
		func(value string) error {
			selectors.roots = append(selectors.roots, value)
			return nil
		})
	uint32Flag(flags, &selectors.depth, "depth", 0, "Descendant levels below each root, 0-32")
	uint32Flag(flags, &selectors.maxGroups, "max-groups", linuxcgroup.MaxGroups, "Groups read across all roots, 1-4096")
}

func resourceGroupSelection(selectors *requestFlags) *v1.ResourceGroupSelection {
	if len(selectors.roots) == 0 {
		return nil
	}
	return &v1.ResourceGroupSelection{Roots: selectors.roots, Depth: selectors.depth, MaxGroups: selectors.maxGroups}
}

// printResourceGroup writes one row. Unavailable values show their status, never zero.
// Paths are quoted: a container can name its groups with terminal control codes.
func printResourceGroup(w io.Writer, group *v1.ResourceGroup) error {
	columns := []string{
		strconv.QuoteToASCII(group.GetRef().GetPath()),
		"id=" + strconv.FormatUint(group.GetRef().GetObjectId(), decimalBase),
		"populated=" + optionalBool(group.GetEventsStatus(), group.Populated),
	}
	if cpu := group.GetCpu(); cpu != nil {
		columns = append(columns, "cpu="+resourceValue(cpu.GetStatStatus(), cpu.UsageUsec, "us"),
			"throttled="+resourceValue(cpu.GetThrottlingStatus(), cpu.ThrottledUsec, "us"),
			"cpu.max="+resourceLimit(cpu.GetMax(), "us"))
	}
	if memory := group.GetMemory(); memory != nil {
		columns = memoryColumns(columns, memory)
	}
	if pids := group.GetPids(); pids != nil {
		columns = append(columns, "pids="+resourceValue(pids.GetCurrentStatus(), pids.Current, ""),
			"pids.max="+resourceLimit(pids.GetMax(), ""))
	}
	if io := group.GetIo(); io != nil {
		value := resourceStatus(io.GetStatus())
		if io.GetStatus() == resourceGroupOK {
			value = strconv.Itoa(len(io.GetDevices())) + " devices"
		}
		columns = append(columns, "io="+value)
	}
	if pressure := group.GetPressure(); pressure != nil {
		columns = append(columns, "psi.cpu="+resourcePressure(pressure.GetCpuStatus(), pressure.GetCpu()),
			"psi.memory="+resourcePressure(pressure.GetMemoryStatus(), pressure.GetMemory()),
			"psi.io="+resourcePressure(pressure.GetIoStatus(), pressure.GetIo()))
	}
	_, err := fmt.Fprintln(w, strings.Join(columns, "\t"))
	return err
}

// memoryColumns prints requested memory sections only; absent submessages print their status.
func memoryColumns(columns []string, memory *v1.ResourceGroupMemory) []string {
	const unrequested = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_UNSPECIFIED
	if memory.GetCurrentStatus() != unrequested {
		columns = append(columns, "memory="+resourceValue(memory.GetCurrentStatus(), memory.CurrentBytes, "B"),
			"memory.max="+resourceLimit(memory.GetMax(), "B"))
	}
	if memory.GetEventsStatus() != unrequested {
		var oomKills *uint64
		if events := memory.GetEvents(); events != nil {
			oomKills = events.OomKill
		}
		columns = append(columns, "oom_kill="+resourceValue(memory.GetEventsStatus(), oomKills, ""))
	}
	if memory.GetSwapCurrentStatus() != unrequested {
		columns = append(columns, "swap="+resourceValue(memory.GetSwapCurrentStatus(), memory.SwapCurrentBytes, "B"))
	}
	return columns
}

func resourceStatus(status v1.ResourceGroupFieldStatus) string {
	name := strings.TrimPrefix(status.String(), "RESOURCE_GROUP_FIELD_STATUS_")
	return strings.ToLower(strings.ReplaceAll(name, "_", "-"))
}

func optionalBool(status v1.ResourceGroupFieldStatus, value *bool) string {
	if status != resourceGroupOK || value == nil {
		return resourceStatus(status)
	}
	return strconv.FormatBool(*value)
}

func resourceValue(status v1.ResourceGroupFieldStatus, value *uint64, unit string) string {
	if status != resourceGroupOK || value == nil {
		return resourceStatus(status)
	}
	text := strconv.FormatUint(*value, decimalBase)
	if unit != "" {
		text += " " + unit
	}
	return text
}

func resourceLimit(limit *v1.ResourceGroupLimit, unit string) string {
	switch {
	case limit == nil:
		return resourceStatus(v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_UNSPECIFIED)
	case limit.GetStatus() == resourceGroupOK && limit.GetUnlimited():
		return "max"
	default:
		return resourceValue(limit.GetStatus(), limit.Value, unit)
	}
}

func resourcePressure(status v1.ResourceGroupFieldStatus, pressure *v1.Pressure) string {
	if status != resourceGroupOK || pressure.GetSome() == nil {
		return resourceStatus(status)
	}
	return fmt.Sprintf("%.2f%%/%dus", pressure.GetSome().GetAvg10(), pressure.GetSome().GetTotalUs())
}
