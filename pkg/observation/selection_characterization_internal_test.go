package observation

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

type selectionCase struct {
	Name       string
	Projection json.RawMessage
	Reply      json.RawMessage
	ReplyErr   string
}

func selectionKey() lifetime { return lifetime{pid: 37, birth: testSelectionBirth} }

func linuxSelectionSource() *hostSource {
	s := testSelectionSource()
	s.collector = linuxProcessSource
	return s
}

func selectionRef(from *hostSource) *v1.ProcessRef {
	return &v1.ProcessRef{HostId: from.host, BootId: from.boot, Namespace: from.namespace, Pid: 37,
		StartToken: testSelectionBirth}
}

func jsonOf(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// inventoryBatchFor is a verified native inventory cut of one section for the selected lifetime.
func inventoryBatchFor(
	from *hostSource,
	section v1.ProcessInventorySection,
	edit func(*v1.ProcessInventory, *v1.Batch),
) *v1.Batch {
	b := testDetailBatch()
	b.ProcessDetail = nil
	if from.collector == linuxProcessSource {
		b.Metadata.Source = linuxProcessSource
	}
	inventory := &v1.ProcessInventory{Ref: selectionRef(from), Section: section}
	b.ProcessInventory = inventory
	if edit != nil {
		edit(inventory, b)
	}
	return b
}

func TestCharacterizeProcessInventoryProjection(t *testing.T) {
	t.Parallel()
	files := v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES
	connections := v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS
	threads := v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS
	unspecified := v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED
	longText := strings.Repeat("x", maxInventoryLabel+1)
	file := func(fd uint32, kind string, edit func(*v1.ProcessFile)) *v1.ProcessFile {
		f := &v1.ProcessFile{Fd: fd, Kind: kind, Path: new("/tmp/x"), Flags: new(uint32(2)), Offset: new(int64(10)),
			AccessMode: v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_ONLY}
		if edit != nil {
			edit(f)
		}
		return f
	}
	conn := func(edit func(*v1.ProcessConnection)) *v1.ProcessConnection {
		c := &v1.ProcessConnection{Fd: 4, Family: "ipv4", Protocol: "tcp", LocalAddress: new("127.0.0.1"),
			LocalPort: new(uint32(80)), RemoteAddress: new("10.0.0.1"), RemotePort: new(uint32(443)),
			State: new("established")}
		if edit != nil {
			edit(c)
		}
		return c
	}
	thread := func(id uint64, edit func(*v1.ProcessThread)) *v1.ProcessThread {
		th := &v1.ProcessThread{ThreadId: id, Name: new("worker"), State: new("running"), CpuUserNs: new(uint64(5)),
			CpuSystemNs: new(uint64(0)), CurrentPriority: new(int32(-3)), BasePriority: new(int32(20))}
		if edit != nil {
			edit(th)
		}
		return th
	}
	type scenario struct {
		name    string
		from    *hostSource
		section v1.ProcessInventorySection // Section requested by the caller.
		cut     v1.ProcessInventorySection // Section the native cut claims.
		edit    func(*v1.ProcessInventory, *v1.Batch)
	}
	set := func(f func(*v1.ProcessInventory)) func(*v1.ProcessInventory, *v1.Batch) {
		return func(i *v1.ProcessInventory, _ *v1.Batch) { f(i) }
	}
	darwin, linux := testSelectionSource(), linuxSelectionSource()
	scenarios := []scenario{
		{name: "files complete", from: darwin, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			i.Files = []*v1.ProcessFile{
				file(0, "regular", nil),
				file(1, "pipe", func(f *v1.ProcessFile) {
					f.Path, f.Flags, f.Offset, f.AccessMode = nil, nil, nil, v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_WRITE_ONLY
				}),
				file(2, "socket", func(f *v1.ProcessFile) {
					f.AccessMode = v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_WRITE
				}),
			}
			i.Truncated, i.Skipped = true, 3
		})},
		{name: "files unsafe offsets and bad paths", from: linux, section: files, cut: files,
			edit: set(func(i *v1.ProcessInventory) {
				i.Files = []*v1.ProcessFile{
					file(0, "regular", func(f *v1.ProcessFile) { f.Offset = new(int64(maxSafeInt + 1)) }),
					file(1, "regular", func(f *v1.ProcessFile) { f.Offset = new(int64(-maxSafeInt - 1)) }),
					file(2, "regular", func(f *v1.ProcessFile) { f.Path = new("bad\npath") }),
					file(3, "regular", func(f *v1.ProcessFile) { f.Path = new("") }),
					file(
						4,
						"regular",
						func(f *v1.ProcessFile) { f.Path = new(strings.Repeat("p", maxInventoryPath+1)) },
					),
					file(5, "regular", func(f *v1.ProcessFile) { f.Path = new("\xff") }),
					file(6, "regular", func(f *v1.ProcessFile) { f.Offset = new(int64(-maxSafeInt)) }),
				}
			})},
		{
			name:    "files only unsafe offset",
			from:    linux,
			section: files,
			cut:     files,
			edit: set(func(i *v1.ProcessInventory) {
				i.Files = []*v1.ProcessFile{
					file(0, "regular", func(f *v1.ProcessFile) { f.Offset = new(int64(maxSafeInt + 1)) }),
				}
			}),
		},
		{name: "files only bad path", from: linux, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			i.Files = []*v1.ProcessFile{file(0, "regular", func(f *v1.ProcessFile) { f.Path = new("bad\npath") })}
		})},
		{name: "files fd too large", from: darwin, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			i.Files = []*v1.ProcessFile{file(math.MaxInt32+1, "regular", nil)}
		})},
		{name: "files fd at limit", from: darwin, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			i.Files = []*v1.ProcessFile{file(math.MaxInt32, "regular", nil)}
		})},
		{name: "files empty kind", from: darwin, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			i.Files = []*v1.ProcessFile{file(1, "", nil)}
		})},
		{name: "files long kind", from: darwin, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			i.Files = []*v1.ProcessFile{file(1, longText, nil)}
		})},
		{name: "files nil entry", from: darwin, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			i.Files = []*v1.ProcessFile{nil}
		})},
		{
			name:    "files with other rows",
			from:    darwin,
			section: files,
			cut:     files,
			edit: set(func(i *v1.ProcessInventory) {
				i.Files, i.Threads = []*v1.ProcessFile{file(1, "regular", nil)}, []*v1.ProcessThread{thread(1, nil)}
			}),
		},
		{
			name:    "files with connection rows",
			from:    darwin,
			section: files,
			cut:     files,
			edit: set(func(i *v1.ProcessInventory) {
				i.Connections = []*v1.ProcessConnection{conn(nil)}
			}),
		},
		{
			name:    "files empty partial native",
			from:    darwin,
			section: files,
			cut:     files,
			edit: func(_ *v1.ProcessInventory, b *v1.Batch) {
				b.Metadata.Partial = true
			},
		},
		{name: "files at row cap", from: darwin, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			for n := range maxInventoryRows {
				i.Files = append(i.Files, file(uint32(n), "regular", nil))
			}
		})},
		{name: "files over row cap", from: darwin, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			for n := range maxInventoryRows + 1 {
				i.Files = append(i.Files, file(uint32(n), "regular", nil))
			}
		})},
		{name: "section mismatch", from: darwin, section: files, cut: threads, edit: set(func(i *v1.ProcessInventory) {
			i.Threads = []*v1.ProcessThread{thread(1, nil)}
		})},
		{name: "unspecified section", from: darwin, section: unspecified, cut: unspecified, edit: nil},
		{name: "foreign ref", from: darwin, section: files, cut: files, edit: set(func(i *v1.ProcessInventory) {
			i.Ref.Pid = 38
		})},
		{name: "lost batch", from: darwin, section: files, cut: files, edit: func(_ *v1.ProcessInventory, b *v1.Batch) {
			b.Lost = 1
		}},
		{name: "connections complete", from: linux, section: connections, cut: connections,
			edit: set(func(i *v1.ProcessInventory) {
				i.Connections = []*v1.ProcessConnection{
					conn(nil),
					conn(func(c *v1.ProcessConnection) {
						c.LocalAddress, c.LocalPort, c.RemoteAddress, c.RemotePort, c.State = nil, nil, nil, nil, nil
					}),
					conn(func(c *v1.ProcessConnection) {
						c.LocalAddress, c.RemoteAddress, c.State = new(
							"bad\x00",
						), new(
							strings.Repeat("a", maxInventoryPath+1),
						), new(
							"",
						)
					}),
				}
				i.Skipped = 1
			})},
		{name: "connections port out of range", from: linux, section: connections, cut: connections,
			edit: set(func(i *v1.ProcessInventory) {
				i.Connections = []*v1.ProcessConnection{
					conn(func(c *v1.ProcessConnection) { c.LocalPort = new(uint32(65536)) }),
				}
			})},
		{name: "connections remote port out of range", from: linux, section: connections, cut: connections,
			edit: set(func(i *v1.ProcessInventory) {
				i.Connections = []*v1.ProcessConnection{
					conn(func(c *v1.ProcessConnection) { c.RemotePort = new(uint32(65536)) }),
				}
			})},
		{name: "connections ports at limit", from: linux, section: connections, cut: connections,
			edit: set(func(i *v1.ProcessInventory) {
				i.Connections = []*v1.ProcessConnection{conn(func(c *v1.ProcessConnection) {
					c.LocalPort, c.RemotePort = new(uint32(65535)), new(uint32(0))
				})}
			})},
		{name: "connections bad family", from: linux, section: connections, cut: connections,
			edit: set(func(i *v1.ProcessInventory) {
				i.Connections = []*v1.ProcessConnection{conn(func(c *v1.ProcessConnection) { c.Family = "" })}
			})},
		{name: "connections bad protocol", from: linux, section: connections, cut: connections,
			edit: set(func(i *v1.ProcessInventory) {
				i.Connections = []*v1.ProcessConnection{conn(func(c *v1.ProcessConnection) { c.Protocol = longText })}
			})},
		{name: "connections fd too large", from: linux, section: connections, cut: connections,
			edit: set(func(i *v1.ProcessInventory) {
				i.Connections = []*v1.ProcessConnection{
					conn(func(c *v1.ProcessConnection) { c.Fd = math.MaxInt32 + 1 }),
				}
			})},
		{name: "connections nil entry", from: linux, section: connections, cut: connections,
			edit: set(func(i *v1.ProcessInventory) { i.Connections = []*v1.ProcessConnection{nil} })},
		{name: "connections with files", from: linux, section: connections, cut: connections,
			edit: set(func(i *v1.ProcessInventory) {
				i.Connections, i.Files = []*v1.ProcessConnection{conn(nil)}, []*v1.ProcessFile{file(1, "regular", nil)}
			})},
		{name: "threads complete", from: linux, section: threads, cut: threads, edit: set(func(i *v1.ProcessInventory) {
			i.Threads = []*v1.ProcessThread{
				thread(1, nil),
				thread(testSelectionBirth, func(th *v1.ProcessThread) {
					th.Name, th.State, th.CpuUserNs, th.CpuSystemNs, th.CurrentPriority, th.BasePriority = nil, nil, nil, nil, nil, nil
				}),
				thread(3, func(th *v1.ProcessThread) {
					th.Name, th.State = new("bad\nname"), new(longText)
					th.CpuUserNs, th.CpuSystemNs = new(uint64(maxSafeInt+1)), new(uint64(maxSafeInt))
				}),
				thread(4, func(th *v1.ProcessThread) { th.Name = new(strings.Repeat("n", maxThreadName)) }),
				thread(5, func(th *v1.ProcessThread) { th.Name = new(strings.Repeat("n", maxThreadName+1)) }),
			}
		})},
		{name: "threads zero id", from: linux, section: threads, cut: threads, edit: set(func(i *v1.ProcessInventory) {
			i.Threads = []*v1.ProcessThread{thread(0, nil)}
		})},
		{
			name:    "threads nil entry",
			from:    linux,
			section: threads,
			cut:     threads,
			edit: set(func(i *v1.ProcessInventory) {
				i.Threads = []*v1.ProcessThread{thread(1, nil), nil}
			}),
		},
		{
			name:    "threads with files",
			from:    linux,
			section: threads,
			cut:     threads,
			edit: set(func(i *v1.ProcessInventory) {
				i.Threads, i.Files = []*v1.ProcessThread{thread(1, nil)}, []*v1.ProcessFile{file(1, "regular", nil)}
			}),
		},
		{
			name:    "threads with connections",
			from:    linux,
			section: threads,
			cut:     threads,
			edit: set(func(i *v1.ProcessInventory) {
				i.Threads, i.Connections = []*v1.ProcessThread{thread(1, nil)}, []*v1.ProcessConnection{conn(nil)}
			}),
		},
		{name: "threads empty", from: darwin, section: threads, cut: threads, edit: nil},
		{name: "threads native partial truncated", from: darwin, section: threads, cut: threads,
			edit: func(i *v1.ProcessInventory, b *v1.Batch) {
				b.Metadata.Partial, i.Truncated = true, true
				i.Threads = []*v1.ProcessThread{thread(1, nil)}
			}},
		{name: "unknown collector", from: &hostSource{collector: "other"}, section: threads, cut: threads, edit: nil},
	}
	cases := make([]selectionCase, 0, len(scenarios))
	for i := range scenarios {
		sc := &scenarios[i]
		batch := inventoryBatchFor(sc.from, sc.cut, sc.edit)
		if sc.from.collector == "other" {
			sc.from = &hostSource{target: sc.from.target, instance: "instance", collector: "other"}
		}
		sample := projectProcessInventory(batch, sc.from, selectionKey(), sc.section)
		c := selectionCase{Name: sc.name, Projection: jsonOf(t, sample)}
		reply, err := encodeSelection(processInventoryRequest{
			processSelectionRequest: testSelectionRequest(), Section: "x",
		}, sc.section, batch, sc.from, selectionKey(), stateUnavailable, CapabilityFailed)
		if err != nil {
			c.ReplyErr = err.Error()
		}
		c.Reply = reply
		cases = append(cases, c)
	}
	requireGolden(t, "process_inventory_projection", cases)
}

func TestCharacterizeProcessSelectionProjection(t *testing.T) {
	t.Parallel()
	ok, denied, unsupported, failed := v1.Code_OK, v1.Code_PERMISSION_DENIED, v1.Code_UNSUPPORTED, v1.Code_INTERNAL
	policy := v1.Code_POLICY_DENIED
	type scenario struct {
		name string
		from *hostSource
		edit func(*v1.ProcessDetail, *v1.Batch)
	}
	set := func(f func(*v1.ProcessDetail)) func(*v1.ProcessDetail, *v1.Batch) {
		return func(d *v1.ProcessDetail, _ *v1.Batch) { f(d) }
	}
	full := func(d *v1.ProcessDetail) {
		d.ExecutableStatus, d.CpuStatus, d.VirtualStatus, d.RusageStatus = ok, ok, ok, ok
		d.Executable = new("/usr/bin/tool")
		d.CpuUserNs, d.CpuSystemNs = new(uint64(1)), new(uint64(2))
		d.VirtualBytes, d.PageFaults, d.RssBytes = new(uint64(4096)), new(uint64(12)), new(uint64(2048))
		d.PhysicalFootprintBytes, d.PageIns = new(uint64(100)), new(uint64(3))
		d.IdleWakeups, d.InterruptWakeups = new(uint64(4)), new(uint64(5))
		d.DiskReadBytes, d.DiskWriteBytes = new(uint64(6)), new(uint64(7))
	}
	cgroup := func(edit func(*v1.ProcessCgroupDetail)) func(*v1.ProcessDetail) {
		return func(d *v1.ProcessDetail) {
			g := &v1.ProcessCgroupDetail{
				MemoryVersion:           "v2",
				CpuVersion:              "v2",
				TasksVersion:            "v2",
				MemoryCurrentStatus:     ok,
				MemoryCurrentBytes:      new(uint64(10)),
				MemoryMaxStatus:         ok,
				MemoryMaxBytes:          new(uint64(100)),
				CpuStatus:               ok,
				CpuQuotaUs:              new(uint64(50)),
				CpuPeriodUs:             new(uint64(100)),
				CpuPeriodsStatus:        ok,
				CpuPeriods:              new(uint64(9)),
				CpuThrottledPeriods:     new(uint64(1)),
				CpuGroupIdentity:        "cpu-id",
				MemoryLimitEventsStatus: ok,
				MemoryLimitEvents:       new(uint64(2)),
				MemoryGroupIdentity:     "mem-id",
				TasksCurrentStatus:      ok,
				TasksCurrent:            new(uint64(3)),
				TasksMaxStatus:          ok,
				TasksMax:                new(uint64(30)),
			}
			if edit != nil {
				edit(g)
			}
			d.Cgroup = g
		}
	}
	both := func(fs ...func(*v1.ProcessDetail)) func(*v1.ProcessDetail) {
		return func(d *v1.ProcessDetail) {
			for _, f := range fs {
				f(d)
			}
		}
	}
	darwin, linux := testSelectionSource(), linuxSelectionSource()
	scenarios := []scenario{
		{"darwin all available", darwin, set(full)},
		{"darwin default fixture", darwin, nil},
		{
			"darwin executable relative",
			darwin,
			set(both(full, func(d *v1.ProcessDetail) { d.Executable = new("bin/tool") })),
		},
		{
			"darwin executable control",
			darwin,
			set(both(full, func(d *v1.ProcessDetail) { d.Executable = new("/bin/to\nol") })),
		},
		{"darwin executable too long", darwin, set(both(full, func(d *v1.ProcessDetail) {
			d.Executable = new("/" + strings.Repeat("e", maxExecutableBytes))
		}))},
		{
			"darwin executable invalid utf8",
			darwin,
			set(both(full, func(d *v1.ProcessDetail) { d.Executable = new("/bin/\xff") })),
		},
		{"darwin cpu unsafe", darwin, set(both(full, func(d *v1.ProcessDetail) {
			d.CpuUserNs, d.CpuSystemNs = new(uint64(maxSafeInt+1)), new(uint64(maxSafeInt+1))
		}))},
		{
			"darwin cpu one unsafe",
			darwin,
			set(both(full, func(d *v1.ProcessDetail) { d.CpuUserNs = new(uint64(maxSafeInt + 1)) })),
		},
		{"darwin virtual unsafe", darwin, set(both(full, func(d *v1.ProcessDetail) {
			d.VirtualBytes, d.PageFaults = new(uint64(maxSafeInt+1)), new(uint64(maxSafeInt+1))
		}))},
		{"darwin rusage only rss", darwin, set(both(full, func(d *v1.ProcessDetail) {
			d.PhysicalFootprintBytes, d.PageIns, d.IdleWakeups, d.InterruptWakeups = nil, nil, nil, nil
			d.DiskReadBytes, d.DiskWriteBytes = nil, nil
		}))},
		{"darwin rusage nothing", darwin, set(both(full, func(d *v1.ProcessDetail) {
			d.RssBytes, d.PhysicalFootprintBytes, d.PageIns, d.IdleWakeups, d.InterruptWakeups = nil, nil, nil, nil, nil
			d.DiskReadBytes, d.DiskWriteBytes = nil, nil
		}))},
		{"darwin rusage only write", darwin, set(both(full, func(d *v1.ProcessDetail) {
			d.RssBytes, d.PhysicalFootprintBytes, d.PageIns, d.IdleWakeups, d.InterruptWakeups = nil, nil, nil, nil, nil
			d.DiskReadBytes = nil
		}))},
		{"darwin denied and unsupported", darwin, set(func(d *v1.ProcessDetail) {
			d.ExecutableStatus, d.CpuStatus, d.VirtualStatus, d.RusageStatus = denied, policy, unsupported, failed
		})},
		{"darwin ignores linux extras", darwin, set(both(full, func(d *v1.ProcessDetail) {
			d.SmapsStatus = &ok
			d.PssBytes, d.PrivateResidentBytes = new(uint64(1)), new(uint64(2))
			cgroup(nil)(d)
		}))},
		{"linux all available", linux, set(both(full, func(d *v1.ProcessDetail) {
			d.SmapsStatus = &ok
			d.PssBytes, d.PrivateResidentBytes = new(uint64(1)), new(uint64(2))
			cgroup(nil)(d)
		}))},
		{"linux no extras", linux, set(full)},
		{"linux rusage only disk", linux, set(both(full, func(d *v1.ProcessDetail) { d.DiskWriteBytes = nil }))},
		{"linux rusage without disk", linux, set(both(full, func(d *v1.ProcessDetail) {
			d.DiskReadBytes, d.DiskWriteBytes = nil, nil
		}))},
		{"linux virtual rss only", linux, set(both(full, func(d *v1.ProcessDetail) {
			d.VirtualBytes, d.PageFaults = nil, nil
		}))},
		{"linux virtual nothing", linux, set(both(full, func(d *v1.ProcessDetail) {
			d.VirtualBytes, d.PageFaults, d.RssBytes = nil, nil, nil
		}))},
		{"linux smaps unsafe", linux, set(both(full, func(d *v1.ProcessDetail) {
			d.SmapsStatus = &ok
			d.PssBytes, d.PrivateResidentBytes = new(uint64(maxSafeInt+1)), new(uint64(2))
		}))},
		{"linux smaps denied", linux, set(both(full, func(d *v1.ProcessDetail) { d.SmapsStatus = &denied }))},
		{"linux smaps unsupported", linux, set(both(full, func(d *v1.ProcessDetail) { d.SmapsStatus = &unsupported }))},
		{"linux cgroup unlimited", linux, set(both(full, cgroup(func(g *v1.ProcessCgroupDetail) {
			g.MemoryMaxBytes, g.MemoryUnlimited = nil, true
			g.CpuQuotaUs, g.CpuUnlimited = nil, true
			g.TasksMax, g.TasksUnlimited = nil, true
		})))},
		{"linux cgroup nothing available", linux, set(both(full, cgroup(func(g *v1.ProcessCgroupDetail) {
			g.MemoryCurrentStatus, g.MemoryMaxStatus, g.CpuStatus, g.CpuPeriodsStatus = denied, unsupported, failed, policy
			g.MemoryLimitEventsStatus, g.TasksCurrentStatus, g.TasksMaxStatus = denied, unsupported, failed
		})))},
		{"linux cgroup unsafe counters", linux, set(both(full, cgroup(func(g *v1.ProcessCgroupDetail) {
			g.MemoryCurrentBytes = new(uint64(maxSafeInt + 1))
			g.MemoryMaxBytes = new(uint64(maxSafeInt + 1))
			g.CpuPeriodUs = nil
			g.CpuPeriods = nil
			g.MemoryLimitEvents = new(uint64(maxSafeInt + 1))
			g.TasksCurrent = nil
		})))},
		{"linux cgroup missing identities", linux, set(both(full, cgroup(func(g *v1.ProcessCgroupDetail) {
			g.CpuGroupIdentity, g.MemoryGroupIdentity = "", ""
		})))},
		{"linux cgroup ambiguous tasks", linux, set(both(full, cgroup(func(g *v1.ProcessCgroupDetail) {
			g.TasksUnlimited = true
		})))},
		{"linux cgroup neither tasks", linux, set(both(full, cgroup(func(g *v1.ProcessCgroupDetail) {
			g.TasksMax = nil
		})))},
		{"linux cgroup quota missing", linux, set(both(full, cgroup(func(g *v1.ProcessCgroupDetail) {
			g.CpuQuotaUs = nil
		})))},
		{"linux cgroup memory max missing", linux, set(both(full, cgroup(func(g *v1.ProcessCgroupDetail) {
			g.MemoryMaxBytes = nil
		})))},
		{"linux cgroup clock", linux, func(d *v1.ProcessDetail, b *v1.Batch) {
			full(d)
			cgroup(nil)(d)
			b.CollectionStartMonotonicNs, b.CollectionEndMonotonicNs = 5_000_000_000, 5_000_000_100
		}},
		{"linux cgroup clock backwards", linux, func(d *v1.ProcessDetail, b *v1.Batch) {
			full(d)
			cgroup(nil)(d)
			b.CollectionStartMonotonicNs, b.CollectionEndMonotonicNs = 5_000_000_100, 5_000_000_000
		}},
		{"linux cgroup clock zero", linux, func(d *v1.ProcessDetail, b *v1.Batch) {
			full(d)
			cgroup(nil)(d)
			b.CollectionStartMonotonicNs, b.CollectionEndMonotonicNs = 0, 5
		}},
		{"observation outside window", darwin, func(d *v1.ProcessDetail, b *v1.Batch) {
			full(d)
			b.Metadata.ObservedUnixNano = b.GetCollectionStartUnixNano() + 10
		}},
		{"other batch instance", darwin, func(d *v1.ProcessDetail, b *v1.Batch) {
			full(d)
			b.InstanceId = "other"
		}},
		{"other ref", darwin, func(d *v1.ProcessDetail, _ *v1.Batch) {
			full(d)
			d.Ref.StartToken++
		}},
		{"unknown collector", &hostSource{target: testSelectionSource().target, instance: "instance", collector: "x"},
			set(full)},
		{"no detail", darwin, func(_ *v1.ProcessDetail, b *v1.Batch) { b.ProcessDetail = nil }},
	}
	cases := make([]selectionCase, 0, len(scenarios))
	for _, sc := range scenarios {
		batch := testDetailBatch()
		if sc.from.collector == linuxProcessSource {
			batch.Metadata.Source = linuxProcessSource
		}
		detail := batch.GetProcessDetail()
		detail.Ref = selectionRef(sc.from)
		if sc.edit != nil {
			sc.edit(detail, batch)
		}
		c := selectionCase{
			Name:       sc.name,
			Projection: jsonOf(t, projectProcessSelection(batch, sc.from, selectionKey())),
		}
		for _, state := range []struct {
			state  string
			reason CapabilityReason
		}{{stateAvailable, CapabilityNone}, {stateDenied, CapabilityPermissionDenied}} {
			reply, err := encodeSelection(processInventoryRequest{processSelectionRequest: testSelectionRequest()},
				v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED, batch, sc.from, selectionKey(),
				state.state, state.reason)
			if err != nil {
				c.ReplyErr += err.Error()
			}
			c.Reply = append(c.Reply, reply...)
			c.Reply = append(c.Reply, '\n')
		}
		c.Reply = jsonOf(t, strings.Split(strings.TrimSpace(string(c.Reply)), "\n"))
		cases = append(cases, c)
	}
	requireGolden(t, "process_selection_projection", cases)
}

func TestCharacterizeEncodeSelectionWithoutBatch(t *testing.T) {
	t.Parallel()
	cases := make([]selectionCase, 0, 4*3*6)
	for _, section := range []v1.ProcessInventorySection{
		v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED,
		v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES,
		v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS,
		v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS,
	} {
		for _, from := range []*hostSource{{}, testSelectionSource(), linuxSelectionSource()} {
			for _, reason := range []CapabilityReason{CapabilityStaleSelection, CapabilityUnsupported, CapabilityPermissionDenied,
				CapabilityPolicyDenied, CapabilityAPIMissing, CapabilityFailed} {
				reply, err := encodeSelection(processInventoryRequest{processSelectionRequest: testSelectionRequest(),
					Section: "s"}, section, nil, from, lifetime{}, stateUnavailable, reason)
				c := selectionCase{Name: section.String() + "/" + from.collector + "/" + string(reason), Reply: reply}
				if err != nil {
					c.ReplyErr = err.Error()
				}
				cases = append(cases, c)
			}
		}
	}
	requireGolden(t, "encode_selection_without_batch", cases)
}

func TestCharacterizeSelectedFieldEvidenceAndStates(t *testing.T) {
	t.Parallel()
	states := []string{"", stateAvailable, stateUnavailable, stateUnsupported, stateDenied}
	type row struct {
		Fields   []string
		Evidence OperationCapability
	}
	out := make([]row, 0, 3*len(states)*len(states)+1)
	for _, a := range states {
		for _, b := range states {
			for _, c := range states[:3] {
				fields := []string{a, b, c}
				out = append(out, row{fields, selectedFieldEvidence(CapabilityProcessOverview, fields)})
			}
		}
	}
	out = append(out, row{nil, selectedFieldEvidence(CapabilityProcessFiles, nil)})
	requireGolden(t, "selected_field_evidence", out)

	type stateRow struct {
		Reason          CapabilityReason
		EvidenceState   string
		ErrorCodeStates []string
	}
	rows := make([]stateRow, 0, 8)
	for _, reason := range []CapabilityReason{CapabilityPermissionDenied, CapabilityPolicyDenied, CapabilityUnsupported,
		CapabilityAPIMissing, CapabilityFailed, CapabilityNone, CapabilityStaleSelection} {
		rows = append(rows, stateRow{Reason: reason, EvidenceState: selectionEvidenceState(reason)})
	}
	codes := make([]string, 0, len(v1.Code_name))
	for code := range v1.Code_name {
		codes = append(codes, v1.Code(code).String()+"="+selectionFieldState(v1.Code(code))+"/"+
			selectionErrorState(&client.Error{Code: v1.Code(code)}))
	}
	slices.Sort(codes)
	rows = append(rows, stateRow{Reason: "codes", ErrorCodeStates: codes})
	requireGolden(t, "selection_states", rows)
}
