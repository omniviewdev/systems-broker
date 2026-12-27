package observation

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type cutLifetime struct {
	PID   uint32
	Birth uint64
}

type cutRowState struct {
	ID          string
	PID         uint32
	PPID        uint32
	Name        string
	IconKey     string
	State       *string
	UserID      *string
	CPUPercent  *float64
	RSSBytes    *uint64
	Threads     *uint32
	StartedAtMs *int64
	Birth       uint64
}

type processCutState struct {
	Started, Ended      bool
	Sequence            uint64
	LastID              string
	SampledAt           int64
	Partial, Truncated  bool
	EnumerationComplete bool
	Source              string
	Rows                []cutRowState
	Parents             []cutLifetime
	Indices             map[string]int
}

type processCutStep struct {
	Err   string
	State processCutState
}

type processCutResult struct {
	Scenario string
	Steps    []processCutStep
	Encoded  *frame[hostSample]
}

func snapshotProcessCut(c *processCut) processCutState {
	out := processCutState{Started: c.started, Ended: c.ended, Sequence: c.sequence, LastID: c.lastID,
		SampledAt: c.sampledAt, Partial: c.partial, Truncated: c.truncated, EnumerationComplete: c.enumerationComplete,
		Source: fmt.Sprintf("%+v", c.hostSource), Indices: map[string]int{}}
	for i := range c.rows {
		r := &c.rows[i]
		out.Rows = append(out.Rows, cutRowState{ID: r.ID, PID: r.PID, PPID: r.PPID, Name: r.Name, IconKey: r.IconKey,
			State: r.State, UserID: r.UserID, CPUPercent: r.CPUPercent, RSSBytes: r.RSSBytes, Threads: r.Threads,
			StartedAtMs: r.StartedAtMs, Birth: r.birth})
	}
	for _, p := range c.parents {
		out.Parents = append(out.Parents, cutLifetime{p.pid, p.birth})
	}
	for k, v := range c.indices {
		out.Indices[fmt.Sprintf("%d/%d", k.pid, k.birth)] = v
	}
	return out
}

type processCutSpec struct {
	name       string
	collector  string
	allowIcons bool
	batches    func(meta *v1.Metadata, ref func(pid uint32, token uint64) *v1.ProcessRef) []*v1.Batch
}

func runProcessCutScenario(t *testing.T, spec *processCutSpec) processCutResult {
	t.Helper()
	meta := &v1.Metadata{HostId: "host", BootId: "boot", Namespace: "pid:[1]", Source: spec.collector,
		ObservedUnixNano: 5 * int64(time.Second), EnumerationComplete: new(true)}
	ref := func(pid uint32, token uint64) *v1.ProcessRef {
		return &v1.ProcessRef{HostId: "host", BootId: "boot", Namespace: "pid:[1]", Pid: pid, StartToken: token}
	}
	cut := processCut{rows: []row{}, indices: make(map[lifetime]int), allowIcons: spec.allowIcons}
	result := processCutResult{Scenario: spec.name}
	for _, b := range spec.batches(meta, ref) {
		if b.GetInstanceId() == "" {
			b.InstanceId = "helper"
		}
		if b.GetSourceGeneration() == "" {
			b.SourceGeneration = "generation"
		}
		step := processCutStep{}
		if err := cut.accept("helper", b); err != nil {
			step.Err = err.Error()
		}
		step.State = snapshotProcessCut(&cut)
		result.Steps = append(result.Steps, step)
	}
	if cut.ended {
		data, err := cut.encode(&frame[hostSample]{})
		if err != nil {
			t.Fatal(err)
		}
		var decoded frame[hostSample]
		if err = json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		result.Encoded = &decoded
	}
	return result
}

func cutBatch(meta *v1.Metadata, kind v1.EventKind, records ...*v1.Record) *v1.Batch {
	return &v1.Batch{Kind: kind, Metadata: meta, Sequence: 7, Records: records, SyncState: v1.SyncState_SYNCHRONIZED}
}

func cutProcess(id string, ref, parent *v1.ProcessRef, edit func(*v1.Process)) *v1.Record {
	p := &v1.Process{Ref: ref, ParentPid: parent.GetPid(), Parent: parent, Name: "name", State: "running",
		UserId: "1000", RssBytes: new(uint64(4096)), Threads: new(uint32(3)), CpuUserNs: new(uint64(1)),
		CpuSystemNs: new(uint64(2)), CpuCores: new(0.5), StartUnixNano: 3 * int64(time.Second)}
	if edit != nil {
		edit(p)
	}
	return &v1.Record{Id: id, Value: &v1.Record_Process{Process: p}}
}

func TestCharacterizeProcessCutAccept(t *testing.T) {
	t.Parallel()
	const linux = "linux/procfs"
	const darwin = "darwin/native/processes"
	iconKey := strings.Repeat("a", 64)
	start := func(m *v1.Metadata) *v1.Batch { return cutBatch(m, v1.EventKind_SNAPSHOT_START) }
	end := func(m *v1.Metadata) *v1.Batch { return cutBatch(m, v1.EventKind_SNAPSHOT_END) }
	specs := []processCutSpec{
		{name: "linux complete tree", collector: linux, allowIcons: true,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{start(m), cutBatch(m, v1.EventKind_SNAPSHOT,
					cutProcess("a", ref(10, 100), ref(1, 50), func(p *v1.Process) {
						p.Name = "kworker/0:1\n\u202e" + strings.Repeat("é", 200)
						p.IconKey = iconKey
					}),
					cutProcess("b", ref(11, 110), ref(10, 100), nil),
					cutProcess("c", ref(12, 0), ref(10, 100), func(p *v1.Process) { p.Name = "" }),
					cutProcess("d", ref(1, 50), nil, func(p *v1.Process) { p.Name = "/sbin/init" })), end(m)}
			}},
		{name: "darwin paths and invalid tokens", collector: darwin,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{
					start(m),
					cutBatch(
						m,
						v1.EventKind_SNAPSHOT,
						cutProcess(
							"a",
							ref(10, 100),
							nil,
							func(p *v1.Process) { p.Name = "/Applications/Some App.app/bin/tool" },
						),
						cutProcess("b", ref(11, 0), nil, nil),
						cutProcess("c", ref(12, 120), nil, func(p *v1.Process) { p.Name = "/" }),
						cutProcess("d", ref(13, 130), nil, func(p *v1.Process) { p.Name = "." }),
						cutProcess("e", ref(14, 140), nil, func(p *v1.Process) { p.IconKey = iconKey }),
					),
					end(m),
				}
			}},
		{name: "parent qualification", collector: darwin,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				foreign := ref(7, 70)
				foreign.BootId = "other-boot"
				return []*v1.Batch{start(m), cutBatch(m, v1.EventKind_SNAPSHOT,
					cutProcess("a", ref(10, 100), ref(7, 70), nil),
					cutProcess("b", ref(11, 110), ref(11, 110), nil),
					cutProcess("c", ref(12, 120), ref(7, 130), nil),
					cutProcess("d", ref(13, 130), foreign, nil),
					cutProcess("e", ref(14, 140), ref(7, 70), func(p *v1.Process) { p.ParentPid = 8 }),
					cutProcess("f", ref(15, 150), nil, func(p *v1.Process) { p.ParentPid = 7 }),
					cutProcess("g", ref(16, 160), ref(7, 160), nil)), end(m)}
			}},
		{name: "metrics missing or unsafe", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{
					start(m),
					cutBatch(
						m,
						v1.EventKind_SNAPSHOT,
						cutProcess(
							"a",
							ref(10, 100),
							nil,
							func(p *v1.Process) { p.RssBytes = new(uint64(maxSafeInt + 1)) },
						),
						cutProcess("b", ref(11, 110), nil, func(p *v1.Process) { p.CpuCores = new(math.NaN()) }),
						cutProcess("c", ref(12, 120), nil, func(p *v1.Process) { p.CpuCores = new(-1.0) }),
						cutProcess("d", ref(13, 130), nil, func(p *v1.Process) { p.CpuCores = new(math.Inf(1)) }),
						cutProcess(
							"e",
							ref(14, 140),
							nil,
							func(p *v1.Process) { p.CpuCores, p.StartUnixNano = nil, 0 },
						),
						cutProcess("f", ref(15, 150), nil, func(p *v1.Process) { p.Threads = nil }),
						cutProcess("g", ref(16, 160), nil, func(p *v1.Process) { p.State, p.UserId = "", "" }),
					),
					end(m),
				}
			}},
		{name: "each missing field marks partial", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{start(m), cutBatch(m, v1.EventKind_SNAPSHOT,
					cutProcess("a", ref(10, 100), nil, func(p *v1.Process) { p.CpuUserNs = nil })), end(m)}
			}},
		{name: "missing system cpu marks partial", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{start(m), cutBatch(m, v1.EventKind_SNAPSHOT,
					cutProcess("a", ref(10, 100), nil, func(p *v1.Process) { p.CpuSystemNs = nil })), end(m)}
			}},
		{name: "missing rss marks partial", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{start(m), cutBatch(m, v1.EventKind_SNAPSHOT,
					cutProcess("a", ref(10, 100), nil, func(p *v1.Process) { p.RssBytes = nil })), end(m)}
			}},
		{name: "foreign identity is skipped", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				foreign := ref(11, 110)
				foreign.Namespace = "pid:[2]"
				return []*v1.Batch{start(m), cutBatch(m, v1.EventKind_SNAPSHOT,
					cutProcess("a", ref(10, 100), nil, nil),
					cutProcess("b", foreign, nil, nil),
					cutProcess("c", ref(0, 1), nil, nil)), end(m)}
			}},
		{name: "incomplete enumeration", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				m.EnumerationComplete = new(false)
				return []*v1.Batch{
					start(m),
					cutBatch(m, v1.EventKind_SNAPSHOT, cutProcess("a", ref(10, 100), nil, nil)),
					end(m),
				}
			}},
		{name: "enumeration unspecified", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				m.EnumerationComplete = nil
				return []*v1.Batch{
					start(m),
					cutBatch(m, v1.EventKind_SNAPSHOT, cutProcess("a", ref(10, 100), nil, nil)),
					end(m),
				}
			}},
		{name: "duplicate lifetime", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{start(m), cutBatch(m, v1.EventKind_SNAPSHOT,
					cutProcess("a", ref(10, 100), nil, nil), cutProcess("b", ref(10, 100), nil, nil)), end(m)}
			}},
		{name: "id order violation across batches", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{start(m),
					cutBatch(m, v1.EventKind_SNAPSHOT, cutProcess("b", ref(10, 100), nil, nil)),
					cutBatch(m, v1.EventKind_SNAPSHOT, cutProcess("c", ref(11, 110), nil, nil)),
					cutBatch(m, v1.EventKind_SNAPSHOT, cutProcess("c", ref(12, 120), nil, nil)),
					cutBatch(m, v1.EventKind_SNAPSHOT, cutProcess("d", ref(12, 120), nil, nil)), end(m)}
			}},
		{name: "invalid id", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{
					start(m),
					cutBatch(m, v1.EventKind_SNAPSHOT, cutProcess("has space", ref(10, 100), nil, nil)),
				}
			}},
		{name: "record without process", collector: linux,
			batches: func(m *v1.Metadata, _ func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{start(m), cutBatch(m, v1.EventKind_SNAPSHOT, &v1.Record{Id: "a"})}
			}},
		{name: "start carries records", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{cutBatch(m, v1.EventKind_SNAPSHOT_START, cutProcess("a", ref(10, 100), nil, nil))}
			}},
		{name: "snapshot before start", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{cutBatch(m, v1.EventKind_SNAPSHOT, cutProcess("a", ref(10, 100), nil, nil))}
			}},
		{
			name:      "end before start",
			collector: linux,
			batches:   func(m *v1.Metadata, _ func(uint32, uint64) *v1.ProcessRef) []*v1.Batch { return []*v1.Batch{end(m)} },
		},
		{name: "end carries records", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{
					start(m),
					cutBatch(m, v1.EventKind_SNAPSHOT_END, cutProcess("a", ref(10, 100), nil, nil)),
				}
			}},
		{name: "batch after end", collector: linux,
			batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{
					start(m),
					end(m),
					cutBatch(m, v1.EventKind_SNAPSHOT, cutProcess("a", ref(10, 100), nil, nil)),
				}
			}},
		{name: "unexpected kinds", collector: linux,
			batches: func(m *v1.Metadata, _ func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				return []*v1.Batch{start(m), cutBatch(m, v1.EventKind_SNAPSHOT_START), cutBatch(m, v1.EventKind_CREATE),
					cutBatch(m, v1.EventKind_UPDATE), cutBatch(m, v1.EventKind_DELETE), cutBatch(m, v1.EventKind_RESET),
					cutBatch(m, v1.EventKind_GAP), cutBatch(m, v1.EventKind_PROGRESS), cutBatch(m, v1.EventKind(99))}
			}},
		{name: "continuation fences", collector: linux,
			batches: func(m *v1.Metadata, _ func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				otherSequence := cutBatch(m, v1.EventKind_SNAPSHOT)
				otherSequence.Sequence++
				otherTime := cutBatch(&v1.Metadata{HostId: "host", BootId: "boot", Namespace: "pid:[1]", Source: linux,
					ObservedUnixNano: 6 * int64(time.Second)}, v1.EventKind_SNAPSHOT)
				otherSource := cutBatch(
					&v1.Metadata{HostId: "host", BootId: "boot", Namespace: "pid:[1]", Source: darwin,
						ObservedUnixNano: 5 * int64(time.Second)},
					v1.EventKind_SNAPSHOT,
				)
				cursor := cutBatch(m, v1.EventKind_SNAPSHOT)
				cursor.NextCursor = "more"
				lost := cutBatch(m, v1.EventKind_SNAPSHOT)
				lost.Lost = 1
				return []*v1.Batch{start(m), otherSequence, otherTime, otherSource, cursor, lost, end(m)}
			}},
		{name: "start without sync state", collector: linux,
			batches: func(m *v1.Metadata, _ func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
				b := start(m)
				b.SyncState = v1.SyncState_GAP_DETECTED
				return []*v1.Batch{b}
			}},
	}
	results := make([]processCutResult, 0, len(specs))
	for i := range specs {
		results = append(results, runProcessCutScenario(t, &specs[i]))
	}
	requireGolden(t, "process_cut_accept", results)
}

func TestCharacterizeProcessCutRowCap(t *testing.T) {
	t.Parallel()
	spec := processCutSpec{name: "row cap", collector: "linux/procfs",
		batches: func(m *v1.Metadata, ref func(uint32, uint64) *v1.ProcessRef) []*v1.Batch {
			records := make([]*v1.Record, 0, maxRows+3)
			for i := range maxRows + 3 {
				records = append(records, cutProcess(fmt.Sprintf("p%05d", i), ref(uint32(i+10), uint64(i+1)), nil, nil))
			}
			// A malformed row beyond the cap is skipped, not rejected.
			records[len(records)-1] = &v1.Record{Id: "p99999"}
			return []*v1.Batch{cutBatch(m, v1.EventKind_SNAPSHOT_START), cutBatch(m, v1.EventKind_SNAPSHOT, records...),
				cutBatch(m, v1.EventKind_SNAPSHOT_END)}
		}}
	r := runProcessCutScenario(t, &spec)
	// Pin the bounded shape rather than the 4096-row bodies.
	type summary struct {
		Errs              []string
		Rows              int
		Truncated         bool
		Partial           bool
		EnumComplete      bool
		Last              string
		EncodedRows       int
		EncodedTruncated  bool
		EncodedEnumerated bool
		Indices           int
	}
	last := r.Steps[len(r.Steps)-1].State
	sum := summary{Rows: len(last.Rows), Truncated: last.Truncated, Partial: last.Partial,
		EnumComplete: last.EnumerationComplete, Last: last.LastID, Indices: len(last.Indices)}
	for _, step := range r.Steps {
		sum.Errs = append(sum.Errs, step.Err)
	}
	if r.Encoded != nil {
		sum.EncodedRows, sum.EncodedTruncated, sum.EncodedEnumerated = len(r.Encoded.Rows), r.Encoded.Truncated,
			r.Encoded.EnumerationComplete
	}
	requireGolden(t, "process_cut_row_cap", sum)
}

func TestCharacterizeProcessCutOversizeEncode(t *testing.T) {
	t.Parallel()
	cut := processCut{indices: map[lifetime]int{}, enumerationComplete: true}
	for i := range 3000 {
		cut.rows = append(cut.rows, row{ID: fmt.Sprintf("%0128d", i), Name: strings.Repeat("<", 255), PPID: 1,
			PID: uint32(i + 2), IconKey: fmt.Sprintf("icon%d", i%7), birth: 1})
		parent := lifetime{pid: 1, birth: 1}
		if i%3 == 0 {
			parent = lifetime{pid: uint32(i/2 + 2), birth: 1}
		}
		cut.parents = append(cut.parents, parent)
		cut.indices[lifetime{pid: uint32(i + 2), birth: 1}] = i
	}
	cut.indices[lifetime{pid: 1, birth: 1}] = 2999
	icons := make([]iconAsset, 0, 7)
	for i := range 7 {
		icons = append(icons, iconAsset{Key: fmt.Sprintf("icon%d", i), PNG: []byte{byte(i)}})
	}
	f := frame[hostSample]{Icons: icons}
	data, err := cut.encode(&f)
	if err != nil {
		t.Fatal(err)
	}
	var decoded frame[hostSample]
	if err = json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	type shape struct {
		Rows, WithParent int
		Icons            []string
		Truncated        bool
		Partial          bool
		EnumComplete     bool
		Bytes            int
		LastRow          string
	}
	s := shape{Rows: len(decoded.Rows), Truncated: decoded.Truncated, Partial: decoded.Partial,
		EnumComplete: decoded.EnumerationComplete, Bytes: len(data)}
	for _, r := range decoded.Rows {
		if r.ParentID != nil {
			s.WithParent++
		}
	}
	for _, icon := range decoded.Icons {
		s.Icons = append(s.Icons, icon.Key)
	}
	slices.Sort(s.Icons)
	s.LastRow = decoded.Rows[len(decoded.Rows)-1].ID
	requireGolden(t, "process_cut_oversize_encode", s)
}
