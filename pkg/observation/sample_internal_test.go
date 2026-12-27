package observation

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestQualifiedParentsAndAtomicCut(t *testing.T) {
	t.Parallel()
	const birth = 1<<53 + 1
	m := &v1.Metadata{
		HostId:              "desktop",
		BootId:              "boot",
		Namespace:           "host",
		ObservedUnixNano:    time.Second.Nanoseconds(),
		EnumerationComplete: new(true),
	}
	ref := func(pid uint32, token uint64) *v1.ProcessRef {
		return &v1.ProcessRef{
			HostId:     m.GetHostId(),
			BootId:     m.GetBootId(),
			Namespace:  m.GetNamespace(),
			Pid:        pid,
			StartToken: token,
		}
	}
	proc := func(id string, identity, parent *v1.ProcessRef) *v1.Record {
		return &v1.Record{
			Id: id,
			Value: &v1.Record_Process{
				Process: &v1.Process{
					Ref:        identity,
					ParentPid:  parent.GetPid(),
					Parent:     parent,
					Name:       "short",
					Arguments:  []string{"never-on-the-wire"},
					Executable: new("/never-on-the-wire"),
				},
			},
		}
	}
	cut := processCut{indices: make(map[lifetime]int)}
	b := &v1.Batch{
		Metadata:         m,
		InstanceId:       "helper",
		SourceGeneration: "cut",
		Sequence:         4,
		Kind:             v1.EventKind_SNAPSHOT_START,
	}
	if err := cut.accept("helper", b); err != nil {
		t.Fatal(err)
	}
	b.Kind = v1.EventKind_SNAPSHOT
	b.Records = []*v1.Record{
		proc("a", ref(41, birth+2), ref(7, birth)), // Older parent lifetime, not present.
		proc("b", ref(42, birth+3), ref(7, birth+1)),
		proc("c", ref(7, birth+1), nil), // Parent after child; adjacent start tokens above 2^53.
	}
	prefix := strings.Repeat("é", 126)
	names := [...]string{prefix + "-aa", prefix + "-bb"}
	b.Records[0].GetProcess().Name = "/never-on-the-wire/" + names[0]
	b.Records[1].GetProcess().Name = names[1]
	if err := cut.accept("helper", b); err != nil {
		t.Fatal(err)
	}
	b.Records, b.Kind = nil, v1.EventKind_SNAPSHOT_END
	b.SourceGeneration = "different"
	if err := cut.accept("helper", b); !errors.Is(err, errCut) || cut.ended {
		t.Fatal("cross-generation snapshot committed")
	}
	b.SourceGeneration = "cut"
	if err := cut.accept("helper", b); err != nil || !cut.ended {
		t.Fatal("valid snapshot was not committed")
	}
	encoded, err := cut.encode(&frame[hostSample]{})
	if err != nil || strings.Contains(string(encoded), "never-on-the-wire") {
		t.Fatal("private enrichment entered projection or encode failed")
	}
	var projected frame[hostSample]
	if json.Unmarshal(encoded, &projected) != nil || len(projected.Rows) != 3 || !projected.EnumerationComplete ||
		projected.Rows[0].Name != names[0] || projected.Rows[1].Name != names[1] {
		t.Fatal("distinct multibyte executable basenames with the same prefix were not preserved")
	}
	if cut.rows[0].ParentID != nil || cut.rows[1].ParentID == nil || *cut.rows[1].ParentID != "c" ||
		cut.rows[1].CPUPercent != nil ||
		cut.rows[1].RSSBytes != nil {
		t.Fatal("lost a lifetime, joined by PID, or invented an unavailable metric")
	}
}

func TestOversizeCutDropsExcludedParentAndIcon(t *testing.T) {
	t.Parallel()
	cut := processCut{
		indices:             make(map[lifetime]int),
		parents:             make([]lifetime, maxRows),
		rows:                make([]row, maxRows),
		enumerationComplete: true,
	}
	parent := lifetime{pid: 1, birth: 10}
	cut.indices[parent] = maxRows - 1
	for i := range cut.rows {
		cut.rows[i] = row{ID: fmt.Sprintf("%0128d", i), Name: strings.Repeat("<", 128), PPID: 1}
		cut.parents[i] = parent
	}
	iconKey := strings.Repeat("a", 64)
	cut.rows[maxRows-1].IconKey = iconKey
	b, err := cut.encode(&frame[hostSample]{Icons: []iconAsset{{Key: iconKey, PNG: []byte{1}}}})
	var out frame[hostSample]
	if err != nil || len(b) > maxFrameBytes || json.Unmarshal(b, &out) != nil || !out.Truncated || !out.Partial ||
		out.EnumerationComplete ||
		len(out.Rows) == 0 ||
		len(out.Rows) == maxRows {
		t.Fatal("oversize observation did not produce a bounded, marked cut")
	}
	if len(out.Icons) != 0 {
		t.Fatal("published an icon for a row outside the admitted cut")
	}
	for _, r := range out.Rows {
		if r.ParentID != nil {
			t.Fatal("published a parent outside the admitted cut")
		}
	}
}

func TestMachCPURateSeparatesWarmupResetAndIdle(t *testing.T) {
	t.Parallel()
	a := cpuPoint{mono: uint64(time.Second), counters: cpuCounters{10, 10, 20, 90}, cores: 8}
	b := cpuPoint{mono: uint64(2 * time.Second), counters: cpuCounters{14, 11, 20, 105}, cores: 8}
	if cpuRate(&cpuPoint{}, &a) != nil || cpuRate(&b, &a) != nil {
		t.Fatal("CPU is unknown without ordered native samples")
	}
	if rate := cpuRate(&a, &b); rate == nil || *rate != 25 {
		t.Fatal("aggregate CPU must be a share of whole-machine non-idle time")
	}
	idle := b
	idle.mono += uint64(time.Second)
	idle.counters[3]++
	if rate := cpuRate(&b, &idle); rate == nil || *rate != 0 {
		t.Fatal("measured idle CPU must be zero, not unknown")
	}
	b.counters[2] = 0
	if cpuRate(&a, &b) != nil {
		t.Fatal("counter reset produced a rate")
	}
	idle.skew = time.Second.Nanoseconds()
	if cpuRate(&b, &idle) != nil {
		t.Fatal("skewed acquisition produced a rate")
	}
}
