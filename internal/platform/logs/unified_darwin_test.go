package logs

import (
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestUnifiedScopedStreamRejectsOtherSubsystems(t *testing.T) {
	const line = `{
		"eventType":"logEvent", "eventMessage":"private <private>", "subsystem":"com.omniview.proof",
		"timestamp":"2025-02-19 16:20:00.000123+0000", "messageType":"Fault", "processImagePath":"/path/to/logger"
	}`
	entry, err := decodeUnified([]byte(line), "com.omniview.proof")
	if err != nil {
		t.Fatal(err)
	}
	if entry.GetMessage() != "private <private>" || entry.GetSubsystem() != "com.omniview.proof" || entry.GetIdentifier() != "logger" ||
		entry.GetSeverity() != v1.LogSeverity_LOG_SEVERITY_CRITICAL || entry.GetTimestampUnixNano() != 1739982000000123000 {
		t.Fatalf("incorrect unified projection: %v", entry)
	}
	_, err = decodeUnified([]byte(line), "com.omniview.Proof")
	requireCode(t, err, v1.Code_DATA_GAP)
}

func TestUnifiedControlFramesDoNotBecomeLogRecords(t *testing.T) {
	for _, line := range []string{`Filtering the log data using "type == 1024"`, `{"count":7,"finished":1}`} {
		entry, err := decodeUnified([]byte(line), "")
		if entry != nil || err != nil {
			t.Fatalf("framing line treated as event: %v, %v", entry, err)
		}
	}
	_, err := decodeUnified([]byte(`{"eventType":"lossEvent"}`), "com.omniview.proof")
	requireCode(t, err, v1.Code_DATA_GAP)
}

func TestUnifiedRejectsPredicateText(t *testing.T) {
	for _, name := range []string{`subsystem:proof" OR TRUEPREDICATE`, `subsystem:foo\bar`, "subsystem:%@", "subsystem:foo\nbar"} {
		err := Subscribe(t.Context(), &v1.LogSubscribeRequest{SourceId: name}, nil)
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
}

func TestUnifiedRejectsRecentContextBeforeStarting(t *testing.T) {
	err := Subscribe(t.Context(), &v1.LogSubscribeRequest{StartMode: v1.LogStartMode_LOG_START_MODE_RECENT_THEN_FOLLOW}, nil)
	requireCode(t, err, v1.Code_UNSUPPORTED)
}
