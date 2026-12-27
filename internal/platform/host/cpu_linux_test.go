//go:build linux

//nolint:testpackage // Tests exercise private native CPU parsing and conversion invariants.
package host

import (
	"bufio"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestCPUTicksUseNativeFrequencyAndKeepGuestSemantics(t *testing.T) {
	t.Parallel()
	c, err := parseCPUTicks("cpu17 100 200 300 400 500 600 700 800 900 1000", 250)
	if err != nil {
		t.Fatal(err)
	}
	if c.GetIndex() != 17 || c.GetUserNs() != 400_000_000 || c.GetNiceNs() != 800_000_000 ||
		c.GetSystemNs() != 1_200_000_000 || c.GetIdleNs() != 1_600_000_000 ||
		c.GetIowaitNs() != 2_000_000_000 || c.GetIrqNs() != 2_400_000_000 ||
		c.GetSoftirqNs() != 2_800_000_000 || c.GetStealNs() != 3_200_000_000 {
		t.Fatalf("wrong native CPU units or guest time counted twice: %v", c)
	}
}

func TestCPUTicksOlderKernelFieldsAreZero(t *testing.T) {
	t.Parallel()
	c, err := parseCPUTicks("cpu 1 2 3 4", 3)
	if err != nil || c.GetIndex() != AggregateCPUIndex || c.GetUserNs() != 333_333_333 ||
		c.GetIowaitNs() != 0 || c.GetIrqNs() != 0 || c.GetSoftirqNs() != 0 || c.GetStealNs() != 0 {
		t.Fatalf("older native CPU record: %+v %v", c, err)
	}
}

func TestCPUTicksRejectMalformedNativeRecords(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"", "cpu 1 2 3", "irq 1 2 3 4", "1 1 2 3 4", "cpu1 -1 2 3 4",
		"cpu1 1 2 3 18446744073709551616", "cpu1 1 2 3 18446744073709551615",
	} {
		if _, err := parseCPUTicks(line, 100); err == nil {
			t.Fatalf("accepted %q", line)
		}
	}
}

func TestCPUScanKeepsAggregateAndSparseCoresOnPartialCut(t *testing.T) {
	t.Parallel()
	s := bufio.NewScanner(strings.NewReader(
		"cpu 200 0 500 500\ncpu0 100 0 300 200\ncpu1 broken\ncpu17 100 0 200 300\nintr 1 2\nbtime 1700000000\n",
	))
	h, m := &v1.Host{}, &v1.Metadata{}
	if err := scanCPUStats(t.Context(), s, h, m, 100); err != nil {
		t.Fatal(err)
	}
	cpus := h.GetCpus()
	if h.GetLogicalCpus() != 2 || len(cpus) != 3 || cpus[0].GetIndex() != AggregateCPUIndex ||
		cpus[1].GetIndex() != 0 || cpus[2].GetIndex() != 17 ||
		cpus[0].GetSystemNs() != cpus[1].GetSystemNs()+cpus[2].GetSystemNs() ||
		h.GetBootUnixNano() != 1_700_000_000_000_000_000 || !m.GetPartial() {
		t.Fatalf("sparse native CPU cut lost usable counters or boot time: %v %v", h, m)
	}
}

func FuzzCPUTicks(f *testing.F) {
	f.Add("cpu0 100 2 30 400 5 6 7 8 9 10")
	f.Add("cpu 1 2 3 4")
	f.Add("")
	f.Fuzz(func(t *testing.T, line string) {
		c, err := parseCPUTicks(line, 100)
		if err != nil {
			return
		}
		if c.GetUserNs()%10_000_000 != 0 || c.GetSystemNs()%10_000_000 != 0 ||
			c.GetIdleNs()%10_000_000 != 0 {
			t.Fatal("native counters lost their accounting tick units")
		}
	})
}

func BenchmarkCPUTicks(b *testing.B) {
	const line = "cpu17 1298483 823 481838 23981381 1823 4128 4918 0 0 0"
	b.ReportAllocs()
	for range b.N {
		if _, err := parseCPUTicks(line, 100); err != nil {
			b.Fatal(err)
		}
	}
}
