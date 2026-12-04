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

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"google.golang.org/protobuf/proto"
)

func requireCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != code {
		t.Fatalf("got %v, want %v", err, code)
	}
}

func TestNativeStreamDeliversBoundedPrefixBeforeLoss(t *testing.T) {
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
		if !started || len(batch.GetEntries()) == 0 || len(batch.GetEntries()) > nativelog.MaxBatchEntries || proto.Size(batch) > nativelog.MaxBatchBytes {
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
	seen := 0
	if _, err := sampleNative(t.Context(), "/usr/bin/awk", []string{`BEGIN { for (i = 0; i < 1500; ++i) print i }`}, func([]byte) (bool, error) {
		seen++
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if seen != maxSampleRows {
		t.Fatalf("examined %d records, want %d", seen, maxSampleRows)
	}
}

func TestEntryBoundsDoNotSplitUTF8(t *testing.T) {
	prefix := strings.Repeat("a", nativelog.MaxMessageBytes-1)
	entry := limitEntry(&v1.LogEntry{Message: prefix + "中", Identifier: strings.Repeat("é", nativelog.MaxFieldBytes)})
	if !entry.GetTruncated() || entry.GetMessage() != prefix || len(entry.GetIdentifier()) != nativelog.MaxFieldBytes ||
		!utf8.ValidString(entry.GetIdentifier()) {
		t.Fatal("entry bounds lost complete text or left invalid UTF-8")
	}
}

func TestNativeLogSourceIntegration(t *testing.T) {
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
	var selected, defaultSource *v1.LogSource
	for _, source := range inventory.GetSources() {
		if source.GetId() == id {
			selected = source
		}
		switch source.GetKind() {
		case v1.LogSourceKind_LOG_SOURCE_KIND_JOURNAL, v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED:
			defaultSource = source
		}
		if source.GetKind() == v1.LogSourceKind_LOG_SOURCE_KIND_KERNEL {
			t.Logf("kernel visibility: %v", source.GetStatus())
		}
	}
	if !inventory.GetIncomplete() || selected == nil || selected.GetStatus() != v1.CapabilityStatus_AVAILABLE || selected.GetNativeName() == "" {
		t.Fatalf("source %q was not available in the bounded sample", id)
	}
	if defaultSource == nil || defaultSource.GetStatus() != v1.CapabilityStatus_AVAILABLE {
		t.Fatal("default source was not readable")
	}
	witness := errors.New("observed requested log source")
	for _, source := range []string{"", id} {
		var attached string
		expected := selected
		if source == "" {
			expected = defaultSource
		}
		err := Subscribe(ctx, &v1.LogSubscribeRequest{SourceId: source}, func(batch *v1.LogBatch) error {
			if batch.GetStarted() {
				if attached != "" || batch.GetSourceId() != expected.GetId() || batch.GetInitialTailEntries() != expected.GetInitialTailEntries() {
					return errors.New("unexpected source identity or initial tail at attachment")
				}
				attached = batch.GetSourceId()
				return nil
			}
			if attached == "" || attached != batch.GetSourceId() || len(batch.GetEntries()) == 0 {
				return errors.New("data arrived without the expected attachment")
			}
			if source == id {
				matchedMarker := marker == ""
				for _, entry := range batch.GetEntries() {
					nativeName := entry.GetUnit()
					if selected.GetKind() == v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED_SUBSYSTEM {
						nativeName = entry.GetSubsystem()
					}
					if nativeName != selected.GetNativeName() {
						return errors.New("native stream returned an event outside its selected source")
					}
					matchedMarker = matchedMarker || entry.GetMessage() == marker
				}
				if !matchedMarker {
					return nil
				}
			}
			return witness
		})
		if !errors.Is(err, witness) {
			t.Fatalf("subscription %q: %v", source, err)
		}
	}
}
