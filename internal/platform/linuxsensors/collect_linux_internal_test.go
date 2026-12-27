//go:build linux

package linuxsensors

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type sysfsFixture struct {
	t                    *testing.T
	root, class, devices string
	nvmeInput            string
}

func (f *sysfsFixture) file(path, content string) {
	f.t.Helper()
	full := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sysfsFixture) link(path, target string) {
	f.t.Helper()
	full := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(f.root, target), full); err != nil {
		f.t.Fatal(err)
	}
}

// chip creates a hwmon directory below device (or below devices/virtual when device is
// empty) and its class link.
func (f *sysfsFixture) chip(id, device string, files map[string]string) string {
	dir := "devices/virtual/hwmon/" + id
	if device != "" {
		dir = "devices/" + device + "/hwmon/" + id
		f.link(dir+"/device", "devices/"+device)
	}
	for name, content := range files {
		f.file(dir+"/"+name, content)
	}
	f.link("class/hwmon/"+id, dir)
	return dir
}

func newFixture(t *testing.T) *sysfsFixture {
	t.Helper()
	root := t.TempDir()
	f := &sysfsFixture{
		t:       t,
		root:    root,
		class:   filepath.Join(root, "class/hwmon"),
		devices: filepath.Join(root, "devices"),
	}
	for _, dir := range []string{"bus/platform", "bus/pci", "bus/scsi", "bus/i2c", "class/nvme"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.link("devices/platform/coretemp.0/subsystem", "bus/platform")
	f.link("devices/platform/nct6775.656/subsystem", "bus/platform")
	f.link("devices/pci0000:00/0000:00:01.0/subsystem", "bus/pci")
	f.link("devices/pci0000:00/0000:00:01.0/nvme/nvme0/subsystem", "class/nvme")
	f.link("devices/pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/subsystem", "bus/scsi")
	f.link("devices/pci0000:00/0000:00:1f.4/i2c-1/1-0048/subsystem", "bus/i2c")
	f.chip("hwmon0", "platform/coretemp.0", map[string]string{
		"name": "coretemp\n", "temp1_input": "45000\n", "temp1_label": "Package id 0\n", "temp1_max": "80000\n",
		"temp1_crit": "100000\n", "temp1_crit_alarm": "0\n", "temp2_input": "-5000\n", "temp2_label": "Core 0\n",
	})
	nvme := f.chip("hwmon1", "pci0000:00/0000:00:01.0/nvme/nvme0", map[string]string{
		"name": "nvme\n", "temp1_input": "31850\n", "temp1_label": "Composite\n", "temp1_alarm": "0\n",
		"temp2_input": "-273150\n", "temp2_label": "Sensor 1\n",
	})
	f.nvmeInput = filepath.Join(root, nvme, "temp1_input")
	f.chip("hwmon2", "pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0", map[string]string{
		"name": "drivetemp\n", "temp1_input": "35000\n", "temp1_crit": "60000\n",
	})
	f.chip("hwmon3", "platform/nct6775.656", map[string]string{
		"name": "nct6798\n", "fan1_input": "1200\n", "fan1_min": "300\n", "fan1_alarm": "1\n", "in0_input": "1104\n",
		"power1_average": "12500000\n", "curr1_input": "n/a\n", "intrusion0_alarm": "1\n", "temp7_max": "90000\n",
	})
	f.chip("hwmon4", "", map[string]string{"name": "acpitz\n", "temp1_input": "27800\n"})
	f.chip(
		"hwmon6",
		"pci0000:00/0000:00:1f.4/i2c-1/1-0048",
		map[string]string{"name": "lm75\n", "temp1_input": "25500\n"},
	)
	f.chip("hwmon5", "", map[string]string{"name": "acpitz\n", "temp1_input": "29800\n"})
	return f
}

func sensors(t *testing.T, b *v1.Batch) map[string]*v1.Sensor {
	t.Helper()
	out := map[string]*v1.Sensor{}
	for _, r := range b.GetRecords() {
		if _, dup := out[r.GetId()]; dup {
			t.Fatalf("duplicate record ID %q", r.GetId())
		}
		out[r.GetId()] = r.GetSensor()
	}
	return out
}

func TestSensorsReadChannelsWithStableIdentity(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	b, err := newProbe(f.class, f.devices, time.Second).Collect(t.Context(), &v1.Request{Probe: Probe})
	if err != nil {
		t.Fatal(err)
	}
	got := sensors(t, b)
	const ok = v1.SensorReadStatus_SENSOR_READ_STATUS_OK
	for id, check := range map[string]func(s *v1.Sensor) bool{
		"sensor/coretemp@platform/coretemp.0/temp1": func(s *v1.Sensor) bool {
			return s.GetValue() == 45 && s.GetLabel() == "Package id 0" && s.GetMaximum() == 80 &&
				s.GetCritical() == 100 && s.CriticalAlarm != nil && !s.GetCriticalAlarm() && s.GetPersistentIdentity() &&
				s.GetAccess() == v1.SensorAccess_SENSOR_ACCESS_CPU && s.GetStatus() == ok
		},
		// Negative temperatures stay negative; an absent limit stays absent.
		"sensor/coretemp@platform/coretemp.0/temp2": func(s *v1.Sensor) bool {
			return s.GetValue() == -5 && s.Maximum == nil
		},
		// The identity stops at the PCI device, not at the probe-ordered nvme0.
		nvmeID: func(s *v1.Sensor) bool {
			return s.GetValue() == 31.85 && s.GetPersistentIdentity() &&
				s.GetAccess() == v1.SensorAccess_SENSOR_ACCESS_DEVICE_COMMAND
		},
		// drivetemp keeps its cached limit and its value is never read.

		"sensor/nct6798@platform/nct6775.656/fan1": func(s *v1.Sensor) bool {
			return s.GetValue() == 1200 && s.GetMinimum() == 300 && s.GetAlarm() &&
				s.GetAccess() == v1.SensorAccess_SENSOR_ACCESS_BUS
		},
		"sensor/nct6798@platform/nct6775.656/in0":    func(s *v1.Sensor) bool { return s.GetValue() == 1.104 },
		"sensor/nct6798@platform/nct6775.656/power1": func(s *v1.Sensor) bool { return s.GetValue() == 12.5 },
		"sensor/nct6798@platform/nct6775.656/curr1": func(s *v1.Sensor) bool {
			return s.GetStatus() == v1.SensorReadStatus_SENSOR_READ_STATUS_MALFORMED && s.Value == nil
		},
		"sensor/nct6798@platform/nct6775.656/temp7": func(s *v1.Sensor) bool {
			return s.GetStatus() == v1.SensorReadStatus_SENSOR_READ_STATUS_NO_VALUE && s.GetMaximum() == 90
		},
		// Chips without a device are told apart by order and are not persistent.
		"sensor/acpitz@/temp1":   func(s *v1.Sensor) bool { return s.GetValue() == 27.8 && !s.GetPersistentIdentity() },
		"sensor/acpitz@#2/temp1": func(s *v1.Sensor) bool { return s.GetValue() == 29.8 && !s.GetPersistentIdentity() },
	} {
		if s := got[id]; s == nil || !check(s) || s.ReadUnixNano == nil {
			t.Errorf("%s: %v", id, s)
		}
	}
	if len(got) != 13 || b.GetMetadata().GetPartial() {
		t.Fatalf("records %d, metadata %v", len(got), b.GetMetadata())
	}
}

func TestSensorsWithoutPersistentIdentityOrReading(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	b, err := newProbe(f.class, f.devices, time.Second).Collect(t.Context(), &v1.Request{Probe: Probe})
	if err != nil {
		t.Fatal(err)
	}
	got := sensors(t, b)
	for id, check := range map[string]func(s *v1.Sensor) bool{
		// The ata and SCSI host numbers depend on probe order, so the identity is not persistent.
		"sensor/drivetemp@pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0/temp1": func(s *v1.Sensor) bool {
			return s.GetStatus() == v1.SensorReadStatus_SENSOR_READ_STATUS_NOT_READ_WAKES_DEVICE && s.Value == nil &&
				s.GetCritical() == 60 && !s.GetPersistentIdentity()
		},
		// NVMe reports 0 K for a sensor it does not implement.
		"sensor/nvme@pci0000:00/0000:00:01.0/temp2": func(s *v1.Sensor) bool {
			return s.GetStatus() == v1.SensorReadStatus_SENSOR_READ_STATUS_UNAVAILABLE && s.Value == nil &&
				s.GetLabel() == "Sensor 1"
		},
		// i2c bus numbers depend on probe order.
		"sensor/lm75@pci0000:00/0000:00:1f.4/i2c-1/1-0048/temp1": func(s *v1.Sensor) bool {
			return s.GetValue() == 25.5 && !s.GetPersistentIdentity()
		},
	} {
		if s := got[id]; s == nil || !check(s) || s.ReadUnixNano == nil {
			t.Errorf("%s: %v", id, s)
		}
	}
}

// block replaces a value file by a FIFO, which blocks open(2) like a driver waiting
// for its device.
func block(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

// unblock answers the blocked reader and puts a regular file back.
func unblock(t *testing.T, f *sysfsFixture, path, value string) {
	t.Helper()
	writer, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writer.WriteString(value); err != nil {
		t.Fatal(err)
	}
	if err = errors.Join(writer.Close(), os.Remove(path)); err != nil {
		t.Fatal(err)
	}
	f.file(path[len(f.root)+1:], value)
}

const nvmeID = "sensor/nvme@pci0000:00/0000:00:01.0/temp1"

// collectNVMe returns the NVMe composite sensor and the whole batch.
func collectNVMe(t *testing.T, p *probe) (*v1.Sensor, *v1.Batch) {
	t.Helper()
	b, err := p.Collect(t.Context(), &v1.Request{Probe: Probe})
	if err != nil {
		t.Fatal(err)
	}
	return sensors(t, b)[nvmeID], b
}

// fakeClock is the probe's read clock in tests; the chip deadline stays real.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newFakeClock(p *probe) *fakeClock {
	clock := &fakeClock{now: time.Unix(1_800_000_000, 0)}
	p.now = clock.Now
	return clock
}

// checkBudgetedCollection collects once: the NVMe chip comes from a read that is no
// later than now, while the CPU chip is read now.
func checkBudgetedCollection(t *testing.T, p *probe, now time.Time) {
	t.Helper()
	b, err := p.Collect(t.Context(), &v1.Request{Probe: Probe})
	if err != nil {
		t.Error(err)
		return
	}
	got := sensors(t, b)
	nvme := got[nvmeID]
	if nvme.GetValue() != 31.85 || nvme.ReadUnixNano == nil || nvme.GetReadUnixNano() > now.UnixNano() {
		t.Errorf("cached NVMe sensor must keep its value and read time: %v", nvme)
	}
	if cpu := got["sensor/coretemp@platform/coretemp.0/temp1"]; cpu.GetReadUnixNano() != now.UnixNano() {
		t.Errorf("CPU sensors are read on every collection: %v", cpu)
	}
}

// Five watches at 250 ms for one minute must read a chip that sends device or bus
// commands at most once per 30 s, while a CPU-register chip is read every time.
func TestCommandChipsAreReadOncePerInterval(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := newProbe(f.class, f.devices, time.Second)
	clock := newFakeClock(p)
	var mu sync.Mutex
	reads := map[string]int{}
	p.hook = func(chip string) {
		mu.Lock()
		defer mu.Unlock()
		reads[chip]++
	}
	const watches, step, minute = 5, 250 * time.Millisecond, time.Minute
	for elapsed := time.Duration(0); elapsed < minute; elapsed += step {
		var wg sync.WaitGroup
		for range watches {
			wg.Go(func() { checkBudgetedCollection(t, p, clock.Now()) })
		}
		wg.Wait()
		clock.advance(step)
	}
	mu.Lock()
	defer mu.Unlock()
	// acpitz is two chips.
	for chip, bound := range map[string][2]int{
		"nvme": {2, 3}, "nct6798": {2, 3}, "lm75": {2, 3}, "drivetemp": {2, 3}, "acpitz": {4, 6},
	} {
		if n := reads[chip]; n < bound[0] || n > bound[1] {
			t.Errorf("%s read %d times in a minute", chip, n)
		}
	}
	if reads["coretemp"] != watches*int(minute/step) {
		t.Errorf("coretemp read %d times", reads["coretemp"])
	}
}

func TestStuckChipDelaysNoOtherChip(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	p := newProbe(f.class, f.devices, 200*time.Millisecond)
	clock := newFakeClock(p)
	collectNVMe(t, p)
	clock.advance(minChipReadInterval)
	block(t, f.nvmeInput)
	started := time.Now()
	s, b := collectNVMe(t, p)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("collection waited %v for a stuck chip", elapsed)
	}
	if s.GetStatus() != v1.SensorReadStatus_SENSOR_READ_STATUS_TIMED_OUT || s.Value != nil ||
		s.GetLabel() != "Composite" {
		t.Fatalf("stuck chip keeps its identity without a value: %v", s)
	}
	if sensors(t, b)["sensor/coretemp@platform/coretemp.0/temp1"].GetValue() != 45 || !b.GetMetadata().GetPartial() ||
		!b.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("other chips and metadata: %v", b.GetMetadata())
	}
	clock.advance(minChipReadInterval)
	if s, _ = collectNVMe(t, p); s.GetStatus() != v1.SensorReadStatus_SENSOR_READ_STATUS_BUSY {
		t.Fatalf("a chip with a pending read must not get a second reader: %v", s)
	}
	unblock(t, f, f.nvmeInput, "41000\n")
	deadline := time.Now().Add(5 * time.Second)
	for s, _ = collectNVMe(t, p); s.GetStatus() != v1.SensorReadStatus_SENSOR_READ_STATUS_OK; {
		if time.Now().After(deadline) {
			t.Fatal("chip stayed busy after its read returned")
		}
		time.Sleep(20 * time.Millisecond)
		s, _ = collectNVMe(t, p)
	}
	if s.GetValue() != 41 {
		t.Fatalf("recovered chip: %v", s)
	}
}

func TestFirstReadOfStuckChipLeavesScanIncomplete(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	block(t, f.nvmeInput)
	t.Cleanup(func() { unblock(t, f, f.nvmeInput, "1\n") })
	s, b := collectNVMe(t, newProbe(f.class, f.devices, 100*time.Millisecond))
	if s != nil || b.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("unknown channels must make the scan incomplete, not empty: %v", b.GetMetadata())
	}
}

// A chip served from its earlier read must keep reporting that its channels were cut.
func TestCachedTruncatedChipKeepsTheGap(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.link("devices/platform/it87.552/subsystem", "bus/platform")
	files := map[string]string{"name": "it8792\n"}
	for i := range maxChannelsPerChip + 1 {
		files["in"+strconv.Itoa(i)+"_input"] = "1000\n"
	}
	f.chip("hwmon7", "platform/it87.552", files)
	p := newProbe(f.class, f.devices, time.Second)
	newFakeClock(p)
	for round := range 2 {
		b, err := p.Collect(t.Context(), &v1.Request{Probe: Probe})
		if err != nil {
			t.Fatal(err)
		}
		if b.GetMetadata().GetEnumerationComplete() || !b.GetMetadata().GetPartial() {
			t.Fatalf("round %d: a truncated chip must leave the scan incomplete: %v", round, b.GetMetadata())
		}
	}
}
