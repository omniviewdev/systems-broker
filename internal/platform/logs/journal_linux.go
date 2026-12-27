package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

// fixedJournalSources counts the all-journal and kernel sources listed before any unit.
const fixedJournalSources = 2

const (
	journalTool    = "/usr/bin/journalctl"
	journalID      = nativelog.JournalID
	kernelID       = "kernel"
	unitPrefix     = nativelog.UnitPrefix
	journalRecent  = "--since=-30min"
	journalVisible = "Only records readable by the current account are included."
	journalFields  = "MESSAGE,PRIORITY,SYSLOG_IDENTIFIER,_SYSTEMD_UNIT,_TRANSPORT"
)

func nativeProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

func journalArgs(lines int, fields string) []string {
	return []string{"--no-pager", "--output=json", "--lines=" + strconv.Itoa(lines), "--output-fields=" + fields}
}

func journalSelector(source, unit string, args []string) []string {
	switch source {
	case journalID:
		return args
	case kernelID:
		return append(args, "--dmesg")
	default:
		// Match one trusted journald-added field. Unlike --unit, this never
		// expands globs or includes manager events about another unit.
		return append(args, "--", "_SYSTEMD_UNIT="+unit)
	}
}

func journalSample(ctx context.Context, args []string, visit func(journalRecord) bool) error {
	diagnostic, _, err := sampleNative(ctx, journalTool, args, func(line []byte) (bool, error) {
		event, err := parseRecord[journalRecord](line)
		if err != nil {
			return false, err
		}
		return visit(event), nil
	})
	if err == nil && strings.Contains(diagnostic, "no journal files were found") {
		return extension.Status(v1.Code_UNSUPPORTED, "no local journal files were found")
	}
	return err
}

func verifyJournalStore(ctx context.Context) error {
	// JSON mode suppresses journalctl's missing-store diagnostic. Make a
	// zero-row access check without JSON and discard any stdout.
	diagnostic, _, err := sampleNative(ctx, journalTool, []string{"--no-pager", "--lines=0"},
		func([]byte) (bool, error) { return false, nil })
	if err == nil && strings.Contains(diagnostic, "no journal files were found") {
		return extension.Status(v1.Code_UNSUPPORTED, "no local journal files were found")
	}
	return err
}

// Discover lists fixed journal scopes and service units seen in a bounded
// recent journal sample. It does not enumerate all journal field values.
func Discover(ctx context.Context) (*v1.LogSourcesResult, error) {
	units := make(map[string]struct{})
	seen := false
	args := append(journalArgs(maxSampleRows, "_SYSTEMD_UNIT"), "--reverse", journalRecent)
	if err := journalSample(ctx, args, func(event journalRecord) bool {
		seen = true
		if servicecontrol.IsExactServiceUnit(event.Unit) {
			units[event.Unit] = struct{}{}
		}
		return len(units) == nativelog.MaxSources-2
	}); err != nil {
		return nil, err
	}
	if !seen {
		if err := verifyJournalStore(ctx); err != nil {
			return nil, err
		}
	}

	kernel := &v1.LogSource{
		Id: kernelID, Label: "Kernel journal", Kind: v1.LogSourceKind_LOG_SOURCE_KIND_KERNEL,
		Status: v1.CapabilityStatus_AVAILABLE, Reason: "Current boot only. " + journalVisible,
	}
	if err := verifyJournal(ctx, kernelID, ""); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		kernel.Status, kernel.Reason = v1.CapabilityStatus_FAILED, "Kernel journal visibility could not be assessed."
		if status, ok := errors.AsType[*extension.Error](err); ok {
			kernel.Status, kernel.Reason = kernelJournalFailure(status.Code, kernel.GetStatus(), kernel.GetReason())
		}
	}
	sources := make([]*v1.LogSource, 0, len(units)+fixedJournalSources)
	sources = append(sources, journalSource(""), kernel)
	names := make([]string, 0, len(units))
	for unit := range units {
		names = append(names, unit)
	}
	slices.Sort(names)
	for _, unit := range names {
		sources = append(sources, journalSource(unit))
	}
	return &v1.LogSourcesResult{Sources: sources, Incomplete: true}, nil
}

func journalSource(unit string) *v1.LogSource {
	if unit != "" {
		return &v1.LogSource{
			Id: unitPrefix + unit, NativeName: unit, Label: unit, Kind: v1.LogSourceKind_LOG_SOURCE_KIND_SYSTEMD_UNIT,
			Status: v1.CapabilityStatus_AVAILABLE, Reason: journalVisible,
		}
	}
	return &v1.LogSource{
		Id:                 journalID,
		Label:              "System journal",
		Kind:               v1.LogSourceKind_LOG_SOURCE_KIND_JOURNAL,
		Status:             v1.CapabilityStatus_AVAILABLE,
		Reason:             journalVisible,
		InitialTailEntries: nativelog.MaxInitialTailEntries,
	}
}

// History uses the journal's time and exact-field indexes to read the newest
// bounded sample in the window, then returns it in native forward order.
func History(ctx context.Context, request *v1.LogHistoryRequest, budget int) (*v1.LogHistoryResult, error) {
	unit := request.GetSystemdUnit()
	source := journalSource(unit)
	args := append(
		journalArgs(nativelog.HistoryEntries(request)+1, journalFields),
		"--reverse",
		"--since="+journalTime(request.GetStartUnixNano()),
		"--until="+journalTime(request.GetEndUnixNano()),
	)
	result, diagnostic, err := readNativeHistory(ctx, journalTool, journalSelector(source.GetId(), unit, args),
		request, source, budget, func(line []byte) (*v1.LogEntry, error) {
			return decodeJournal(line, source.GetId(), unit)
		})
	if err != nil {
		return nil, err
	}
	if strings.Contains(diagnostic, "no journal files were found") {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "no local journal files were found")
	}
	if len(result.GetEntries()) == 0 && !result.GetTruncated() {
		if verifyJournalStoreErr := verifyJournalStore(ctx); verifyJournalStoreErr != nil {
			return nil, verifyJournalStoreErr
		}
	}
	slices.Reverse(result.GetEntries())
	return result, nil
}

func journalTime(nanos int64) string {
	const second, microsecond = int64(time.Second), int64(time.Microsecond)
	return fmt.Sprintf("@%d.%06d", nanos/second, nanos%second/microsecond)
}

// kernelJournalFailure refines the kernel journal's status and reason from the native error code.
func kernelJournalFailure(code v1.Code, status v1.CapabilityStatus, reason string) (v1.CapabilityStatus, string) {
	if code == v1.Code_PERMISSION_DENIED {
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED, "Native access to the kernel journal was denied."
	}
	if code == v1.Code_NOT_FOUND {
		return v1.CapabilityStatus_CAP_NOT_ASSESSED, "No readable kernel entries were found for the current boot."
	}
	if code == v1.Code_DEADLINE_EXCEEDED || code == v1.Code_RESOURCE_EXHAUSTED {
		return v1.CapabilityStatus_RESOURCE_LIMIT, "Kernel journal visibility check reached its work limit."
	}
	if code == v1.Code_UNSUPPORTED {
		return v1.CapabilityStatus_CAP_API_MISSING, "The kernel journal is unavailable."
	}
	return status, reason
}

func verifyJournal(ctx context.Context, source, unit string) error {
	// A quiet exact unit is a valid filter even when it has no retained rows.
	// Check native access without an unbounded search for a historical match.
	args := journalArgs(1, "_SYSTEMD_UNIT,_TRANSPORT")
	var matched bool
	if err := journalSample(ctx, journalSelector(source, unit, args), func(event journalRecord) bool {
		matched = event.inScope(source, unit)
		return false // Wait for the tool to confirm access, even after the record.
	}); err != nil {
		return err
	}
	if matched {
		return nil
	}
	if err := verifyJournalStore(ctx); err != nil {
		return err
	}
	if source != kernelID {
		return nil
	}
	return extension.Status(v1.Code_NOT_FOUND, "no readable kernel journal entries for the current boot")
}

// Subscribe follows the current account's journal. Only the default journal
// supports a bounded recent suffix. No journal cursor or replay is provided.
func Subscribe(ctx context.Context, request *v1.LogSubscribeRequest, emit func(*v1.LogBatch) error) error {
	source := request.GetSourceId()
	if source == "" {
		source = journalID
	}
	var unit string
	if source != journalID && source != kernelID {
		var ok bool
		if unit, ok = strings.CutPrefix(source, unitPrefix); !ok || !servicecontrol.IsExactServiceUnit(unit) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "expected an exact journal source ID")
		}
	}
	initialTail, err := journalInitialTail(source, request.GetStartMode())
	if err != nil {
		return err
	}
	if verifyJournalErr := verifyJournal(ctx, source, unit); verifyJournalErr != nil {
		return verifyJournalErr
	}
	args := append(journalArgs(int(initialTail), journalFields), "--follow", "--quiet")
	return streamNative(
		ctx,
		journalTool,
		journalSelector(source, unit, args),
		source,
		initialTail,
		func(line []byte) (*v1.LogEntry, error) {
			return decodeJournal(line, source, unit)
		},
		emit,
	)
}

func journalInitialTail(source string, mode v1.LogStartMode) (uint32, error) {
	switch mode {
	case v1.LogStartMode_LOG_START_MODE_UNSPECIFIED:
		if source == journalID {
			return nativelog.MaxInitialTailEntries, nil
		}
		return 0, nil
	case v1.LogStartMode_LOG_START_MODE_LIVE:
		return 0, nil
	case v1.LogStartMode_LOG_START_MODE_RECENT_THEN_FOLLOW:
		if source == journalID {
			return nativelog.MaxInitialTailEntries, nil
		}
		return 0, extension.Status(v1.Code_UNSUPPORTED, "recent context is only available for the system journal")
	default:
		return 0, extension.Status(v1.Code_INVALID_ARGUMENT, "invalid log start mode")
	}
}

// Journal JSON preserves multiple values and nonprintable bytes as arrays.
// Optional labels are only projected if the utility supplies a text value.
type journalText struct {
	value     string
	nonText   bool
	overLimit bool
}

func (t *journalText) UnmarshalJSON(data []byte) error {
	if data[0] != '"' {
		// Without --all, journalctl replaces fields over its JSON size
		// limit with null rather than building arbitrary-sized objects.
		*t = journalText{nonText: true, overLimit: data[0] == 'n'}
		return nil
	}
	*t = journalText{}
	return json.Unmarshal(data, &t.value)
}

type journalMessage struct {
	journalText

	present bool
}

func (m *journalMessage) UnmarshalJSON(data []byte) error {
	m.present = true
	if err := m.journalText.UnmarshalJSON(data); err != nil || data[0] != '[' {
		return err
	}
	var octets []byte
	if decoded := json.Unmarshal(data, &octets) == nil; !decoded || !journalOctetsAreText(octets) {
		return nil
	}
	m.journalText = journalText{value: string(octets)}
	return nil
}

func journalOctetsAreText(data []byte) bool {
	for len(data) != 0 {
		ch, size := utf8.DecodeRune(data)
		if ch == utf8.RuneError && size == 1 {
			return false
		}
		if unicode.IsControl(ch) && ch != '\n' && ch != '\r' && ch != '\t' && ch != '\x1b' {
			return false
		}
		data = data[size:]
	}
	return true
}

type journalRecord struct {
	Message   journalMessage `json:"MESSAGE"`
	Priority  journalText    `json:"PRIORITY"`
	Ident     journalText    `json:"SYSLOG_IDENTIFIER"`
	Unit      string         `json:"_SYSTEMD_UNIT"`
	Transport string         `json:"_TRANSPORT"`
	Timestamp string         `json:"__REALTIME_TIMESTAMP"`
}

func (event *journalRecord) inScope(source, unit string) bool {
	switch source {
	case journalID:
		return true
	case kernelID:
		return event.Transport == "kernel"
	default:
		return event.Unit == unit
	}
}

func decodeJournal(line []byte, source, unit string) (*v1.LogEntry, error) {
	event, err := parseRecord[journalRecord](line)
	if err != nil {
		return nil, err
	}
	if !event.inScope(source, unit) {
		return nil, extension.Status(v1.Code_DATA_GAP, "native journal record did not match the selected source")
	}
	var timestamp int64
	if micros, parseIntErr := strconv.ParseInt(
		event.Timestamp,
		10,
		64,
	); parseIntErr == nil && micros > 0 &&
		micros <= math.MaxInt64/int64(time.Microsecond) {
		timestamp = micros * int64(time.Microsecond)
	}
	return limitEntry(&v1.LogEntry{
		TimestampUnixNano: timestamp,
		RawLevel:          event.Priority.value,
		Severity:          journalSeverity(event.Priority.value),
		Message:           event.Message.value,
		MessageOmitted:    !event.Message.present || event.Message.nonText,
		Identifier:        event.Ident.value,
		Unit:              event.Unit,
		Truncated:         event.Message.overLimit || event.Priority.overLimit || event.Ident.overLimit,
	}), nil
}

func journalSeverity(level string) v1.LogSeverity {
	if len(level) != 1 || level[0] < '0' || level[0] > '7' {
		return v1.LogSeverity_LOG_SEVERITY_UNSPECIFIED
	}
	return v1.LogSeverity_LOG_SEVERITY_EMERGENCY - v1.LogSeverity(level[0]-'0')
}
