//go:build linux

package linuxcgroup

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	fixtureHost      = "0123456789abcdef0123456789abcdef"
	fixtureBoot      = "01234567-89ab-cdef-0123-456789abcdef"
	fixtureNamespace = "cgroup:[4026531835]"
	fixtureMountinfo = "22 1 0:21 / /sys rw - sysfs sysfs rw\n" +
		"30 22 0:26 / /sys/fs/cgroup rw,nosuid - cgroup2 cgroup2 rw,nsdelegate\n"
	allControllers = "cpuset cpu io memory pids\n"
)

type fixture struct {
	t    testing.TB
	root string
}

// newFixture builds the broker identity, mount table and an empty cgroup2 root.
func newFixture(t testing.TB) fixture {
	t.Helper()
	f := fixture{t: t, root: t.TempDir()}
	f.write("etc/machine-id", fixtureHost+"\n")
	f.write("proc/sys/kernel/random/boot_id", fixtureBoot+"\n")
	f.write("proc/self/mountinfo", fixtureMountinfo)
	f.write("proc/pressure/cpu", "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")
	f.mkdir("proc/self/ns")
	if err := os.Symlink(fixtureNamespace, filepath.Join(f.root, "proc/self/ns/cgroup")); err != nil {
		t.Fatal(err)
	}
	f.group(".", map[string]string{"cgroup.controllers": allControllers})
	return f
}

func (f fixture) path(name string) string {
	return filepath.Join(f.root, "sys/fs/cgroup", filepath.FromSlash(name))
}

func (f fixture) mkdir(name string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Join(f.root, filepath.FromSlash(name)), 0o700); err != nil {
		f.t.Fatal(err)
	}
}

func (f fixture) write(name, value string) {
	f.t.Helper()
	path := filepath.Join(f.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// group creates a group directory with exactly these files.
func (f fixture) group(name string, files map[string]string) {
	f.t.Helper()
	if err := os.MkdirAll(f.path(name), 0o700); err != nil {
		f.t.Fatal(err)
	}
	for file, value := range files {
		if err := os.WriteFile(filepath.Join(f.path(name), file), []byte(value), 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f fixture) inode(name string) uint64 {
	f.t.Helper()
	info, err := os.Stat(f.path(name))
	if err != nil {
		f.t.Fatal(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		f.t.Fatal("no native inode")
	}
	return stat.Ino
}

// fullGroup returns the files of a group with every reported controller enabled.
func fullGroup() map[string]string {
	return map[string]string{
		"cgroup.controllers": allControllers,
		"cgroup.events":      "populated 1\nfrozen 0\n",
		"cgroup.pressure":    "1\n",
		"cpu.stat": "usage_usec 9000\nuser_usec 6000\nsystem_usec 3000\ncore_sched.force_idle_usec 0\n" +
			"nr_periods 40\nnr_throttled 4\nthrottled_usec 1200\nnr_bursts 0\nburst_usec 0\n",
		"cpu.max":             "50000 100000\n",
		"memory.current":      "4096000\n",
		"memory.peak":         "8192000\n",
		"memory.min":          "0\n",
		"memory.low":          "max\n",
		"memory.high":         "1073741824\n",
		"memory.max":          "max\n",
		"memory.swap.current": "0\n",
		"memory.swap.peak":    "4096\n",
		"memory.swap.max":     "max\n",
		"memory.stat": "anon 1000\nfile 2000\nkernel 300\nkernel_stack 16384\npagetables 40\nsock 0\nshmem 7\n" +
			"file_mapped 8\nfile_dirty 9\nfile_writeback 10\nswapcached 11\nanon_thp 0\nslab_reclaimable 12\n" +
			"slab_unreclaimable 13\npgfault 14\npgmajfault 15\nworkingset_refault_anon 16\nworkingset_refault_file 17\n",
		"memory.events":   "low 0\nhigh 2\nmax 3\noom 1\noom_kill 1\noom_group_kill 0\n",
		"pids.current":    "5\n",
		"pids.peak":       "9\n",
		"pids.max":        "max\n",
		"pids.events":     "max 0\n",
		"io.stat":         "253:0 rbytes=10 wbytes=20 rios=1 wios=2 dbytes=0 dios=0\n8:0 rbytes=10 wbytes=20 rios=1 wios=2 dbytes=0 dios=0 cost.vrate=100.00\n",
		"cpu.pressure":    "some avg10=1.50 avg60=0.50 avg300=0.10 total=4000\nfull avg10=0.25 avg60=0.10 avg300=0.00 total=1000\n",
		"memory.pressure": "some avg10=0.00 avg60=0.00 avg300=0.00 total=10\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=5\n",
		"io.pressure":     "some avg10=0.00 avg60=0.00 avg300=0.00 total=30\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=20\n",
	}
}

func withFiles(files map[string]string, changes map[string]string) map[string]string {
	out := maps.Clone(files)
	for name, value := range changes {
		if value == "" {
			delete(out, name)
		} else {
			out[name] = value
		}
	}
	return out
}

func allFields() []string {
	return []string{
		FieldCPU, FieldMemory, FieldMemoryStat, FieldMemoryEvents, FieldSwap, FieldPids, FieldIO, FieldPressure,
	}
}

func (f fixture) collect(p *probe, depth, maxGroups uint32, roots ...string) *v1.Batch {
	f.t.Helper()
	batch, err := p.Collect(f.t.Context(), &v1.Request{
		Probe:  Probe,
		Fields: allFields(),
		Filter: &v1.Filter{
			ResourceGroups: &v1.ResourceGroupSelection{Roots: roots, Depth: depth, MaxGroups: maxGroups},
		},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return batch
}

func groupsByPath(batch *v1.Batch) map[string]*v1.ResourceGroup {
	out := make(map[string]*v1.ResourceGroup, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		out[record.GetResourceGroup().GetRef().GetPath()] = record.GetResourceGroup()
	}
	return out
}

func limitation(batch *v1.Batch, prefix string) bool {
	return slices.ContainsFunc(batch.GetMetadata().GetLimitations(), func(s string) bool {
		return strings.HasPrefix(s, prefix)
	})
}
