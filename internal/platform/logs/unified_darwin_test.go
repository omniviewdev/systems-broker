//nolint:testpackage // Private decoders and history readers need native fixtures.
package logs

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
)

func TestUnifiedScopedStreamRejectsOtherSubsystems(t *testing.T) {
	t.Parallel()
	const line = `{
		"eventType":"logEvent", "eventMessage":"private <private>", "subsystem":"com.omniview.proof",
		"timestamp":"2025-02-19 16:20:00.000123+0000", "messageType":"Fault", "processImagePath":"/path/to/logger"
	}`
	entry, err := decodeUnified([]byte(line), "com.omniview.proof")
	if err != nil {
		t.Fatal(err)
	}
	if entry.GetMessage() != "private <private>" || entry.GetSubsystem() != "com.omniview.proof" ||
		entry.GetIdentifier() != "logger" ||
		entry.GetSeverity() != v1.LogSeverity_LOG_SEVERITY_CRITICAL ||
		entry.GetTimestampUnixNano() != 1739982000000123000 {
		t.Fatalf("incorrect unified projection: %v", entry)
	}
	_, err = decodeUnified([]byte(line), "com.omniview.Proof")
	requireCode(t, err, v1.Code_DATA_GAP)
}

func TestUnifiedControlFramesDoNotBecomeLogRecords(t *testing.T) {
	t.Parallel()
	for _, line := range []string{`Filtering the log data using "type == 1024"`, `{"count":7,"finished":1}`} {
		entry, err := decodeUnified([]byte(line), "")
		if entry != nil || !errors.Is(err, errSkipRecord) {
			t.Fatalf("framing line treated as event: %v, %v", entry, err)
		}
	}
	_, err := decodeUnified([]byte(`{"eventType":"lossEvent"}`), "com.omniview.proof")
	requireCode(t, err, v1.Code_DATA_GAP)
}

func TestUnifiedRejectsPredicateText(t *testing.T) {
	t.Parallel()
	for _, name := range []string{`subsystem:proof" OR TRUEPREDICATE`, `subsystem:foo\bar`, "subsystem:%@", "subsystem:foo\nbar"} {
		err := Subscribe(t.Context(), &v1.LogSubscribeRequest{SourceId: name}, nil)
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
}

func TestUnifiedRejectsRecentContextBeforeStarting(t *testing.T) {
	t.Parallel()
	err := Subscribe(
		t.Context(),
		&v1.LogSubscribeRequest{StartMode: v1.LogStartMode_LOG_START_MODE_RECENT_THEN_FOLLOW},
		nil,
	)
	requireCode(t, err, v1.Code_UNSUPPORTED)
}

func TestUnifiedHistoryRefusesServiceScope(t *testing.T) {
	t.Parallel()
	_, err := History(t.Context(), &v1.LogHistoryRequest{
		SystemdUnit: "unrelated.service", StartUnixNano: 1, EndUnixNano: 2,
	}, nativelog.MaxHistoryBytes)
	requireCode(t, err, v1.Code_UNSUPPORTED)
}

func TestNativeUnifiedHistoryBeforeReader(t *testing.T) {
	t.Parallel()
	if os.Getenv("SYSTEMS_BROKER_LOG_INTEGRATION_HISTORY") != "1" {
		t.Skip("set SYSTEMS_BROKER_LOG_INTEGRATION_HISTORY=1 to record a disposable native marker")
	}
	emitter := buildNativeHistoryEmitter(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	marker := "systems-broker-history-" + rand.Text()
	start := time.Now().UnixNano()
	if err := exec.CommandContext(ctx, emitter, marker).Run(); err != nil {
		t.Fatal(err)
	}
	request := &v1.LogHistoryRequest{
		StartUnixNano: start, EndUnixNano: time.Now().UnixNano(), MaxEntries: nativelog.MaxHistoryEntries,
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		result, err := History(ctx, request, nativelog.MaxHistoryBytes)
		if err != nil || result.GetSource().GetKind() != v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED ||
			result.GetSource().GetNativeName() != "" {
			t.Fatalf("target-wide unified history: source=%v, error=%v", result.GetSource(), err)
		}
		for _, entry := range result.GetEntries() {
			if entry.GetMessage() == marker && entry.GetSubsystem() == "com.omniview.systems-broker-test" {
				if entry.GetTimestampUnixNano() < request.GetStartUnixNano() ||
					entry.GetTimestampUnixNano() > request.GetEndUnixNano() {
					t.Fatalf("saved event is outside the requested history window: %v", entry)
				}
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("native log store did not return the marker emitted before any reader")
		case <-ticker.C:
		}
	}
}

func buildNativeHistoryEmitter(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	emitter := filepath.Join(t.TempDir(), "broker-history-emitter")
	cmd := exec.CommandContext(ctx, "/usr/bin/cc", "-x", "c", "-o", emitter, "-")
	cmd.Stdin = strings.NewReader(`
#include <os/log.h>

int main(int argc, const char *argv[]) {
    if (argc != 2) return 1;
    os_log_t log = os_log_create("com.omniview.systems-broker-test", "history");
    os_log_error(log, "%{public}s", argv[1]);
    return 0;
}
`)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build disposable native history emitter: %s: %v", output, err)
	}
	return emitter
}
