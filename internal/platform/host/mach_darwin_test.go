//go:build darwin

//nolint:testpackage // Test native tick conversion without exposing Mach ABI details as public API.
package host

import (
	"testing"

	"github.com/shirou/gopsutil/v4/cpu"
)

func TestMachCPUAccountingPreservesNativeCounterOrder(t *testing.T) {
	t.Parallel()
	load := machCPULoad{ticks: [machCPUStateCount]uint32{128, 256, 384, 512}}
	counter := machCPUTimes("cpu17", &load)
	if counter.CPU != "cpu17" || counter.User != 128/cpu.ClocksPerSec ||
		counter.System != 256/cpu.ClocksPerSec || counter.Idle != 384/cpu.ClocksPerSec ||
		counter.Nice != 512/cpu.ClocksPerSec {
		t.Fatalf("native Mach counters changed meaning: %+v", counter)
	}
	wire, valid := convertCPU(17, &counter)
	if !valid || wire.GetIndex() != 17 || wire.GetUserNs() == 0 || wire.GetSystemNs() == 0 ||
		wire.GetIdleNs() == 0 || wire.GetNiceNs() == 0 {
		t.Fatalf("native Mach counters not represented in host record: %v", wire)
	}
}
