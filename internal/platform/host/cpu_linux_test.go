//go:build linux

//nolint:testpackage // Tests exercise private native CPU parsing and conversion invariants.
package host

import (
	"testing"

	"github.com/shirou/gopsutil/v4/cpu"
)

func TestCPUTicksUseNativeFrequencyAndKeepGuestSemantics(t *testing.T) {
	t.Parallel()
	c, err := parseCPUTicks("cpu17 100 200 300 400 500 600 700 800 900 1000")
	if err != nil {
		t.Fatal(err)
	}
	if c.CPU != "cpu17" || c.User != 100/cpu.ClocksPerSec || c.Nice != 200/cpu.ClocksPerSec ||
		c.System != 300/cpu.ClocksPerSec ||
		c.Idle != 400/cpu.ClocksPerSec ||
		c.Iowait != 500/cpu.ClocksPerSec ||
		c.Irq != 600/cpu.ClocksPerSec ||
		c.Softirq != 700/cpu.ClocksPerSec ||
		c.Steal != 800/cpu.ClocksPerSec ||
		c.Guest != 900/cpu.ClocksPerSec ||
		c.GuestNice != 1000/cpu.ClocksPerSec {
		t.Fatalf("wrong native CPU units: %+v", c)
	}
	// Guest is a subset of user/nice, not a field to add or subtract here.
	wire, ok := convertCPU(17, &c)
	if !ok || wire.GetUserNs() != uint64(100/cpu.ClocksPerSec*1e9) {
		t.Fatal("guest time changed user counter")
	}
}

func TestCPUTicksOlderKernelFieldsAreZero(t *testing.T) {
	t.Parallel()
	c, err := parseCPUTicks("cpu 1 2 3 4")
	if err != nil || c.Iowait != 0 || c.Irq != 0 || c.Softirq != 0 || c.Steal != 0 || c.Guest != 0 || c.GuestNice != 0 {
		t.Fatalf("older native CPU record: %+v %v", c, err)
	}
}

func TestCPUTicksRejectMalformedNativeRecords(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"", "cpu 1 2 3", "irq 1 2 3 4", "cpu1 -1 2 3 4", "cpu1 1 2 3 18446744073709551616"} {
		if _, err := parseCPUTicks(line); err == nil {
			t.Fatalf("accepted %q", line)
		}
	}
}

func FuzzCPUTicks(f *testing.F) {
	f.Add("cpu0 100 2 30 400 5 6 7 8 9 10")
	f.Add("cpu 1 2 3 4")
	f.Add("")
	f.Fuzz(func(t *testing.T, line string) {
		c, err := parseCPUTicks(line)
		if err != nil {
			return
		}
		if c.CPU != "cpu" {
			if _, indexErr := cpuIndex(c.CPU); indexErr != nil {
				t.Fatal("invalid CPU index accepted")
			}
		}
		if c.User < 0 || c.System < 0 || c.Idle < 0 {
			t.Fatal("negative CPU counter accepted")
		}
	})
}

func BenchmarkCPUTicks(b *testing.B) {
	const line = "cpu17 1298483 823 481838 23981381 1823 4128 4918 0 0 0"
	b.ReportAllocs()
	for range b.N {
		if _, err := parseCPUTicks(line); err != nil {
			b.Fatal(err)
		}
	}
}
