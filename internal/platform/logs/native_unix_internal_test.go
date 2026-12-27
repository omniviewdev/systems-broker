//go:build darwin || linux

package logs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func requireCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != code {
		t.Fatalf("got %v, want %v", err, code)
	}
}

func TestNativeStreamDeliversBoundedPrefixBeforeLoss(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	message := strings.Repeat("a", nativelog.MaxMessageBytes)
	started := false
	seen := 0
	err := streamNative(ctx, "/usr/bin/awk", []string{`BEGIN {
		for (i = 0; i < 50; ++i) print i;
		for (i = 0; i < 140000; ++i) printf "x";
		print "";
	}`}, "proof", 0, func(line []byte) (*v1.LogEntry, error) {
		i, err := strconv.ParseInt(strings.TrimSpace(string(line)), 10, 64)
		return &v1.LogEntry{TimestampUnixNano: i, Message: message}, err
	}, func(batch *v1.LogBatch) error {
		if batch.GetStarted() {
			if started || len(batch.GetEntries()) != 0 {
				return errors.New("invalid start frame")
			}
			started = true
			return nil
		}
		if !started || len(batch.GetEntries()) == 0 || len(batch.GetEntries()) > nativelog.MaxBatchEntries ||
			proto.Size(batch) > nativelog.MaxBatchBytes {
			return fmt.Errorf("invalid frame (%d bytes, %d entries)", proto.Size(batch), len(batch.GetEntries()))
		}
		for _, entry := range batch.GetEntries() {
			if entry.GetTimestampUnixNano() != int64(seen) {
				return fmt.Errorf("out-of-order event: got %d, want %d", entry.GetTimestampUnixNano(), seen)
			}
			seen++
		}
		return nil
	})
	requireCode(t, err, v1.Code_DATA_GAP)
	if seen != 50 {
		t.Fatalf("lost already decoded entries: got %d, want 50", seen)
	}
}

func TestNativeStreamCancellationInterruptsIdleRead(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- streamNative(ctx, "/bin/sleep", []string{"10"}, "proof", 0, func([]byte) (*v1.LogEntry, error) {
			return nil, errors.New("unexpected native output")
		}, func(batch *v1.LogBatch) error {
			if !batch.GetStarted() {
				return errors.New("unexpected data frame")
			}
			close(started)
			return nil
		})
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("native reader did not start: %v", err)
	case <-ctx.Done():
		t.Fatal("timed out starting idle reader")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("idle stream cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("idle native process was not interrupted and reaped")
	}
}

func TestSampleCapsExaminationWhenNoSourceMatches(t *testing.T) {
	t.Parallel()
	seen := 0
	if _, _, err := sampleNative(
		t.Context(),
		"/usr/bin/awk",
		[]string{`BEGIN { for (i = 0; i < 1500; ++i) print i }`},
		func([]byte) (bool, error) {
			seen++
			return false, nil
		},
	); err != nil {
		t.Fatal(err)
	}
	if seen != maxSampleRows {
		t.Fatalf("examined %d records, want %d", seen, maxSampleRows)
	}
}

func TestNativeHistoryRespectsTimeRowAndByteBounds(t *testing.T) {
	t.Parallel()
	source := &v1.LogSource{Id: "fixture"}
	decode := func(line []byte) (*v1.LogEntry, error) {
		stamp, err := strconv.ParseInt(strings.TrimSpace(string(line)), 10, 64)
		return &v1.LogEntry{TimestampUnixNano: stamp, Message: strings.Repeat("x", 512)}, err
	}
	args := []string{`BEGIN { print 9; print 10; print 12; print 21; }`}
	for _, fixture := range []struct {
		name    string
		entries uint32
		budget  int
	}{
		{name: "entry count", entries: 1, budget: nativelog.MaxHistoryBytes},
		{name: "response bytes", entries: 10, budget: 640},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			request := &v1.LogHistoryRequest{StartUnixNano: 10, EndUnixNano: 20, MaxEntries: fixture.entries}
			got, _, err := readNativeHistory(t.Context(), "/usr/bin/awk", args, request, source, fixture.budget, decode)
			if err != nil || !got.GetTruncated() || len(got.GetEntries()) != 1 ||
				got.GetEntries()[0].GetTimestampUnixNano() != 10 || proto.Size(got) > fixture.budget {
				t.Fatalf("history escaped bounds or lost the inclusive start: %v, %v", got, err)
			}
		})
	}
	request := &v1.LogHistoryRequest{StartUnixNano: 10, EndUnixNano: 12}
	got, diagnostic, err := readNativeHistory(
		t.Context(),
		"/usr/bin/awk",
		args,
		request,
		source,
		nativelog.MaxHistoryBytes,
		decode,
	)
	if diagnostic != "" {
		t.Fatalf("clean native exit wrote a diagnostic: %q", diagnostic)
	}
	if err != nil || got.GetTruncated() || len(got.GetEntries()) != 2 ||
		got.GetEntries()[1].GetTimestampUnixNano() != 12 {
		t.Fatalf("history escaped its window or lost the inclusive end: %v, %v", got, err)
	}
}

func TestNativeHistoryCancellationReapsIdleReaderWithoutPublishing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		request := &v1.LogHistoryRequest{StartUnixNano: 1, EndUnixNano: 2}
		got, _, err := readNativeHistory(ctx, "/usr/bin/awk",
			[]string{`BEGIN { print "ready"; fflush(); while (1) { } }`}, request,
			&v1.LogSource{Id: "fixture"}, nativelog.MaxHistoryBytes, func([]byte) (*v1.LogEntry, error) {
				close(entered)
				return &v1.LogEntry{TimestampUnixNano: 1}, nil
			})
		if got != nil {
			err = fmt.Errorf("canceled history published entries: %v", got)
		}
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("native history ended before cancellation: %v", err)
	case <-time.After(time.Second):
		t.Fatal("timed out starting native history reader")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("native history cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled native history reader did not exit")
	}
}

func TestEntryBoundsDoNotSplitUTF8(t *testing.T) {
	t.Parallel()
	prefix := strings.Repeat("a", nativelog.MaxMessageBytes-1)
	entry := limitEntry(&v1.LogEntry{Message: prefix + "中", Identifier: strings.Repeat("é", nativelog.MaxFieldBytes)})
	if !entry.GetTruncated() || entry.GetMessage() != prefix || len(entry.GetIdentifier()) != nativelog.MaxFieldBytes ||
		!utf8.ValidString(entry.GetIdentifier()) {
		t.Fatal("entry bounds lost complete text or left invalid UTF-8")
	}
}

// integrationSources finds the requested source and the default readable
// source in an inventory.
func integrationSources(
	t *testing.T, inventory *v1.LogSourcesResult, id string,
) (*v1.LogSource, *v1.LogSource) {
	t.Helper()
	var selected, defaultSource *v1.LogSource
	for _, source := range inventory.GetSources() {
		if source.GetId() == id {
			selected = source
		}
		if kind := source.GetKind(); kind == v1.LogSourceKind_LOG_SOURCE_KIND_JOURNAL ||
			kind == v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED {
			defaultSource = source
		}
		if source.GetKind() == v1.LogSourceKind_LOG_SOURCE_KIND_KERNEL {
			t.Logf("kernel visibility: %v", source.GetStatus())
		}
	}
	return selected, defaultSource
}

// selectedBatchMatches checks that every entry of a batch belongs to the
// selected source and reports whether the marker, when one is set, was seen.
func selectedBatchMatches(batch *v1.LogBatch, selected *v1.LogSource, marker string) (bool, error) {
	matchedMarker := marker == ""
	for _, entry := range batch.GetEntries() {
		nativeName := entry.GetUnit()
		if selected.GetKind() == v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED_SUBSYSTEM {
			nativeName = entry.GetSubsystem()
		}
		if nativeName != selected.GetNativeName() {
			return false, errors.New("native stream returned an event outside its selected source")
		}
		matchedMarker = matchedMarker || entry.GetMessage() == marker
	}
	return matchedMarker, nil
}

// integrationSubscription checks the batches of one subscription against the
// source that it must attach to.
type integrationSubscription struct {
	source, id, marker string
	expected, selected *v1.LogSource
	attached           string
	witness            error
}

// batch accepts the attachment batch, then returns the witness error once data
// from the expected source has been observed.
func (s *integrationSubscription) batch(batch *v1.LogBatch) error {
	if batch.GetStarted() {
		if s.attached != "" || batch.GetSourceId() != s.expected.GetId() ||
			batch.GetInitialTailEntries() != s.expected.GetInitialTailEntries() {
			return errors.New("unexpected source identity or initial tail at attachment")
		}
		s.attached = batch.GetSourceId()
		return nil
	}
	if s.attached == "" || s.attached != batch.GetSourceId() || len(batch.GetEntries()) == 0 {
		return errors.New("data arrived without the expected attachment")
	}
	if s.source == s.id {
		matchedMarker, err := selectedBatchMatches(batch, s.selected, s.marker)
		if err != nil {
			return err
		}
		if !matchedMarker {
			return nil
		}
	}
	return s.witness
}

func TestNativeLogSourceIntegration(t *testing.T) {
	t.Parallel()
	id := os.Getenv("SYSTEMS_BROKER_LOG_INTEGRATION_SOURCE")
	if id == "" {
		t.Skip("set SYSTEMS_BROKER_LOG_INTEGRATION_SOURCE to an active platform source ID")
	}
	marker := os.Getenv("SYSTEMS_BROKER_LOG_INTEGRATION_MARKER")
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	inventory, err := Discover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	selected, defaultSource := integrationSources(t, inventory, id)
	if !inventory.GetIncomplete() || selected == nil || selected.GetStatus() != v1.CapabilityStatus_AVAILABLE ||
		selected.GetNativeName() == "" {
		t.Fatalf("source %q was not available in the bounded sample", id)
	}
	if defaultSource == nil || defaultSource.GetStatus() != v1.CapabilityStatus_AVAILABLE {
		t.Fatal("default source was not readable")
	}
	witness := errors.New("observed requested log source")
	for _, source := range []string{"", id} {
		subscription := &integrationSubscription{
			source: source, id: id, marker: marker, expected: selected, selected: selected, witness: witness,
		}
		if source == "" {
			subscription.expected = defaultSource
		}
		subscribeErr := Subscribe(ctx, &v1.LogSubscribeRequest{SourceId: source}, subscription.batch)
		if !errors.Is(subscribeErr, witness) {
			t.Fatalf("subscription %q: %v", source, subscribeErr)
		}
	}
}
