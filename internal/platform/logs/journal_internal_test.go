//go:build linux

package logs

import (
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestJournalServiceRequiresTrustedUnit(t *testing.T) {
	t.Parallel()
	const unit = "worker@data.service"
	entry, err := decodeJournal([]byte(`{
		"_SYSTEMD_UNIT":"worker@data.service", "MESSAGE":"ready", "PRIORITY":"4",
		"SYSLOG_IDENTIFIER":"worker", "__REALTIME_TIMESTAMP":"1740000000000123"
	}`), unitPrefix+unit, unit)
	if err != nil {
		t.Fatal(err)
	}
	if entry.GetUnit() != unit || entry.GetMessage() != "ready" || entry.GetIdentifier() != "worker" ||
		entry.GetSeverity() != v1.LogSeverity_LOG_SEVERITY_WARNING || entry.GetTimestampUnixNano() != 1740000000000123000 {
		t.Fatalf("incorrect journal projection: %v", entry)
	}
	for _, line := range []string{
		`{"UNIT":"worker@data.service", "MESSAGE":"pretends to be worker"}`,
		`{"_SYSTEMD_UNIT":"worker@database.service", "MESSAGE":"different instance"}`,
	} {
		_, decodeJournalErr := decodeJournal([]byte(line), unitPrefix+unit, unit)
		requireCode(t, decodeJournalErr, v1.Code_DATA_GAP)
	}
}

func TestJournalBinaryAndInvalidTime(t *testing.T) {
	t.Parallel()
	entry, err := decodeJournal(
		[]byte(
			`{"_TRANSPORT":"kernel", "MESSAGE":[0,255,42], "PRIORITY":"0", "__REALTIME_TIMESTAMP":"9223372036854775807"}`,
		),
		kernelID,
		"",
	)
	if err != nil {
		t.Fatal(err)
	}
	if !entry.GetMessageOmitted() || entry.GetMessage() != "" || entry.GetTimestampUnixNano() != 0 ||
		entry.GetSeverity() != v1.LogSeverity_LOG_SEVERITY_EMERGENCY {
		t.Fatalf("binary journal event misrepresented: %v", entry)
	}
	_, err = decodeJournal(
		[]byte(`{"_TRANSPORT":"syslog", "SYSLOG_IDENTIFIER":"kernel", "MESSAGE":"imposter"}`),
		kernelID,
		"",
	)
	requireCode(t, err, v1.Code_DATA_GAP)
}

func TestJournalRejectsNonLiteralScope(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unit:*.service", "unit:/foo.service", "unit:foo.timer", "unit:foo.service + _TRANSPORT=kernel"} {
		err := Subscribe(t.Context(), &v1.LogSubscribeRequest{SourceId: name}, nil)
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
}

func TestJournalOmitsNativeOversizedMessage(t *testing.T) {
	t.Parallel()
	entry, err := decodeJournal([]byte(`{"MESSAGE":null,"SYSLOG_IDENTIFIER":"service"}`), journalID, "")
	if err != nil {
		t.Fatal(err)
	}
	if !entry.GetTruncated() || !entry.GetMessageOmitted() || entry.GetMessage() != "" ||
		entry.GetIdentifier() != "service" {
		t.Fatalf("incorrect native omission: %v", entry)
	}
}

func TestJournalTextOctetsPreserveANSIMultiline(t *testing.T) {
	t.Parallel()
	entry, err := decodeJournal(
		[]byte(`{"MESSAGE":[27,91,51,49,109,82,69,68,27,91,48,109,10,116,97,105,108]}`),
		journalID,
		"",
	)
	if err != nil {
		t.Fatal(err)
	}
	if entry.GetMessageOmitted() || entry.GetMessage() != "\x1b[31mRED\x1b[0m\ntail" {
		t.Fatalf("ASCII log formatting lost: %v", entry)
	}
	entry, err = decodeJournal([]byte(`{"MESSAGE":["first","second"]}`), journalID, "")
	if err != nil {
		t.Fatal(err)
	}
	if !entry.GetMessageOmitted() || entry.GetMessage() != "" {
		t.Fatalf("multi-valued journal content misrepresented: %v", entry)
	}
}

func TestRecentContextCannotWidenJournalScope(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"kernel", "unit:worker.service"} {
		err := Subscribe(
			t.Context(),
			&v1.LogSubscribeRequest{SourceId: source, StartMode: v1.LogStartMode_LOG_START_MODE_RECENT_THEN_FOLLOW},
			nil,
		)
		requireCode(t, err, v1.Code_UNSUPPORTED)
	}
}
