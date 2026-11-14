package benchmarks

import (
	"fmt"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

var viewSink *client.View

func snapshotEvents(batch *v1.Batch) []*v1.Batch {
	events := make([]*v1.Batch, 0, len(batch.Records)/128+3)
	events = append(events, &v1.Batch{Kind: v1.EventKind_SNAPSHOT_START, Sequence: batch.Sequence, InstanceId: batch.InstanceId, SourceGeneration: batch.SourceGeneration})
	for offset := 0; offset < len(batch.Records); offset += 128 {
		events = append(events, &v1.Batch{Kind: v1.EventKind_SNAPSHOT, Records: batch.Records[offset:min(offset+128, len(batch.Records))], Sequence: batch.Sequence, InstanceId: batch.InstanceId, SourceGeneration: batch.SourceGeneration})
	}
	events = append(events, &v1.Batch{Kind: v1.EventKind_SNAPSHOT_END, Sequence: batch.Sequence, InstanceId: batch.InstanceId, SourceGeneration: batch.SourceGeneration})
	return events
}

func BenchmarkProcessSnapshotReconstruction(b *testing.B) {
	for _, count := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("records=%d", count), func(b *testing.B) {
			events := snapshotEvents(processTable(count))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				view := new(client.View)
				for _, event := range events {
					if err := view.Apply(event); err != nil {
						b.Fatal(err)
					}
				}
				viewSink = view
			}
		})
	}
}

func BenchmarkProcessDeltaApply(b *testing.B) {
	for _, count := range []int{100, 1000, 10000} {
		for _, percent := range []int{1, 10, 100} {
			b.Run(fmt.Sprintf("records=%d/changed=%d%%", count, percent), func(b *testing.B) {
				baseline := processTable(count)
				view := new(client.View)
				for _, event := range snapshotEvents(baseline) {
					if err := view.Apply(event); err != nil {
						b.Fatal(err)
					}
				}
				changed := max(1, count*percent/100)
				updated := processTable(changed)
				for _, record := range updated.Records {
					record.GetProcess().CpuUserNs += 100_000_000
					record.GetProcess().CpuSystemNs += 10_000_000
				}
				delta := &v1.Batch{Kind: v1.EventKind_UPDATE, Sequence: baseline.Sequence, InstanceId: baseline.InstanceId, SourceGeneration: baseline.SourceGeneration, Records: updated.Records}
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					delta.Sequence++
					if err := view.Apply(delta); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(changed), "records/op")
				viewSink = view
			})
		}
	}
}

func BenchmarkProcessViewSnapshot(b *testing.B) {
	for _, count := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("records=%d", count), func(b *testing.B) {
			view := new(client.View)
			for _, event := range snapshotEvents(processTable(count)) {
				if err := view.Apply(event); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				records, _, _, _ := view.Snapshot()
				if len(records) != count {
					b.Fatal("view lost records")
				}
			}
		})
	}
}
