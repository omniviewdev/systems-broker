//go:build linux

package procfs

import "testing"

func TestPressureKernelRecords(t *testing.T) {
	t.Parallel()
	const some = "some avg10=12.34 avg60=0.20 avg300=0.01 total=12345678901234"
	const full = "full avg10=0.00 avg60=0.00 avg300=0.00 total=0"
	for _, raw := range []string{some, some + "\n" + full + "\n"} {
		cpu := ParsePressure(raw, false)
		if cpu.GetSome().GetAvg10() != 12.34 || cpu.GetSome().GetAvg60() != 0.20 ||
			cpu.GetSome().GetAvg300() != 0.01 || cpu.GetSome().GetTotalUs() != 12345678901234 || cpu.GetFull() != nil {
			t.Fatalf("incorrect CPU PSI: %v", cpu)
		}
	}
	io := ParsePressure(some+"\n"+full, true)
	if io.GetFull() == nil || io.GetFull().GetAvg10() != 0 || io.GetFull().GetTotalUs() != 0 {
		t.Fatalf("I/O zero full line not preserved: %v", io)
	}
	io = ParsePressure(some+"\nfull avg10=NaN avg60=0 avg300=0 total=0", true)
	if io.GetSome() == nil || io.GetFull() != nil {
		t.Fatalf("malformed full line hid valid some or appeared as zero: %v", io)
	}
	for _, raw := range []string{"", some + "\n" + some, "some avg10=0 avg60=0 avg300=0 total=-1", "some avg10=0 avg60=0 total=0"} {
		if value := ParsePressure(raw, true); value != nil {
			t.Fatalf("invalid PSI %q produced %v", raw, value)
		}
	}
}
