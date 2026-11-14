package benchmarks_test

import (
	"fmt"
	"runtime"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func snapshotEvents(batch *v1.Batch) []*v1.Batch {
	records := batch.GetRecords()
	events := make([]*v1.Batch, 0, len(records)/128+3)
	events = append(
		events,
		&v1.Batch{
			Kind:             v1.EventKind_SNAPSHOT_START,
			Sequence:         batch.GetSequence(),
			InstanceId:       batch.GetInstanceId(),
			SourceGeneration: batch.GetSourceGeneration(),
		},
	)
	for offset := 0; offset < len(records); offset += 128 {
		events = append(
			events,
			&v1.Batch{
				Kind:             v1.EventKind_SNAPSHOT,
				Records:          records[offset:min(offset+128, len(records))],
				Sequence:         batch.GetSequence(),
				InstanceId:       batch.GetInstanceId(),
				SourceGeneration: batch.GetSourceGeneration(),
			},
		)
	}
	events = append(
		events,
		&v1.Batch{
			Kind:             v1.EventKind_SNAPSHOT_END,
			Sequence:         batch.GetSequence(),
			InstanceId:       batch.GetInstanceId(),
			SourceGeneration: batch.GetSourceGeneration(),
		},
	)
	return events
}

func BenchmarkProcessSnapshotReconstruction(b *testing.B) {
	runProcessCases(b, benchmarkProcessSnapshotReconstruction)
}

func benchmarkProcessSnapshotReconstruction(b *testing.B, batch *v1.Batch) {
	b.Helper()
	events := snapshotEvents(batch)
	var result *client.View
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		view := new(client.View)
		for _, event := range events {
			if err := view.Apply(event); err != nil {
				b.Fatal(err)
			}
		}
		result = view
	}
	runtime.KeepAlive(result)
}

func newBenchmarkView(b *testing.B, batch *v1.Batch) *client.View {
	b.Helper()
	view := new(client.View)
	for _, event := range snapshotEvents(batch) {
		if err := view.Apply(event); err != nil {
			b.Fatal(err)
		}
	}
	return view
}

func processDelta(baseline *v1.Batch, percent int) *v1.Batch {
	records := baseline.GetRecords()
	changed := max(1, len(records)*percent/100)
	updated := make([]*v1.Record, changed)
	for i, record := range records[:changed] {
		updated[i] = proto.Clone(record).(*v1.Record)
		process := updated[i].GetProcess()
		process.CpuUserNs = process.GetCpuUserNs() + 100_000_000
		process.CpuSystemNs = process.GetCpuSystemNs() + 10_000_000
	}
	return &v1.Batch{
		Kind:             v1.EventKind_UPDATE,
		Sequence:         baseline.GetSequence(),
		InstanceId:       baseline.GetInstanceId(),
		SourceGeneration: baseline.GetSourceGeneration(),
		Records:          updated,
	}
}

func BenchmarkProcessDeltaApply(b *testing.B) {
	runProcessCases(b, benchmarkProcessDeltaCases)
}

func benchmarkProcessDeltaCases(b *testing.B, baseline *v1.Batch) {
	b.Helper()
	for _, percent := range []int{1, 10, 100} {
		b.Run(fmt.Sprintf("changed=%d%%", percent), func(b *testing.B) {
			benchmarkProcessDeltaApply(b, baseline, percent)
		})
	}
}

func benchmarkProcessDeltaApply(b *testing.B, baseline *v1.Batch, percent int) {
	b.Helper()
	view := newBenchmarkView(b, baseline)
	delta := processDelta(baseline, percent)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		delta.Sequence = delta.GetSequence() + 1
		if err := view.Apply(delta); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(len(delta.GetRecords())), "records/op")
	runtime.KeepAlive(view)
}

func BenchmarkProcessViewSnapshot(b *testing.B) {
	runProcessCases(b, benchmarkProcessViewSnapshot)
}

func benchmarkProcessViewSnapshot(b *testing.B, batch *v1.Batch) {
	b.Helper()
	view := newBenchmarkView(b, batch)
	count := len(batch.GetRecords())
	var result []*v1.Record
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		records, _, _, _ := view.Snapshot()
		if len(records) != count {
			b.Fatal("view lost records")
		}
		result = records
	}
	runtime.KeepAlive(result)
}
