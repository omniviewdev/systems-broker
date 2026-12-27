package logs

import (
	"bytes"
	"context"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	unifiedTool      = "/usr/bin/log"
	unifiedID        = nativelog.UnifiedID
	subsystemPrefix  = "subsystem:"
	maxSubsystemName = 255
	unifiedVisible   = "Default and higher levels visible to the current account. macOS privacy redaction applies."
	// Utility arguments that more than one invocation repeats.
	styleFlag         = "--style"
	ndjsonStyle       = "ndjson"
	colorFlag         = "--color"
	colorNone         = "none"
	unifiedHistoryRun = 2500 * time.Millisecond // Total read time that History allows itself.
)

func nativeProcAttr() *syscall.SysProcAttr {
	// Keep the reader in the broker's process group on Darwin.
	return nil
}

func validSubsystem(name string) bool {
	if len(name) == 0 || len(name) > maxSubsystemName {
		return false
	}
	for _, ch := range name {
		if !asciiNameChar(ch) {
			return false
		}
	}
	return true
}

// Only validated, literal subsystem names can reach this predicate builder.
func subsystemPredicate(subsystem string) string {
	return `subsystem == "` + subsystem + `"`
}

func unifiedSample(ctx context.Context, window, predicate string, visit func(unifiedHeader) bool) error {
	args := []string{
		"show",
		"--last",
		window,
		styleFlag,
		ndjsonStyle,
		colorFlag,
		colorNone,
		"--no-pager",
		"--predicate",
		predicate,
	}
	_, _, err := sampleNative(ctx, unifiedTool, args, func(line []byte) (bool, error) {
		event, err := parseRecord[unifiedHeader](line)
		if err != nil {
			return false, err
		}
		if !event.valid() {
			return false, badRecord()
		}
		return event.EventType == "logEvent" && visit(event), nil
	})
	return err
}

// Discover samples only a recent slice of the visible default-level log store.
// Subsystems outside this sample or safe literal grammar are not enumerated.
func Discover(ctx context.Context) (*v1.LogSourcesResult, error) {
	subsystems := make(map[string]struct{})
	if err := unifiedSample(ctx, "5s", `type == logEvent AND subsystem != ""`, func(event unifiedHeader) bool {
		if validSubsystem(event.Subsystem) {
			subsystems[event.Subsystem] = struct{}{}
		}
		return len(subsystems) == nativelog.MaxSources-1
	}); err != nil {
		return nil, err
	}
	sources := make([]*v1.LogSource, 1, len(subsystems)+1)
	sources[0] = unifiedSource()
	names := make([]string, 0, len(subsystems))
	for subsystem := range subsystems {
		names = append(names, subsystem)
	}
	slices.Sort(names)
	for _, subsystem := range names {
		sources = append(sources, &v1.LogSource{
			Id:         subsystemPrefix + subsystem,
			NativeName: subsystem,
			Label:      subsystem,
			Kind:       v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED_SUBSYSTEM,
			Status:     v1.CapabilityStatus_AVAILABLE,
			Reason:     unifiedVisible,
		})
	}
	return &v1.LogSourcesResult{Sources: sources, Incomplete: true}, nil
}

func unifiedSource() *v1.LogSource {
	return &v1.LogSource{
		Id: unifiedID, Label: "Unified log", Kind: v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED,
		Status: v1.CapabilityStatus_AVAILABLE, Reason: unifiedVisible,
	}
}

// History never infers a unified-log subsystem from a launchd label.
func History(ctx context.Context, request *v1.LogHistoryRequest, budget int) (*v1.LogHistoryResult, error) {
	if request.GetSystemdUnit() != "" {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "unified log history supports target-wide scope only")
	}
	history, err := newNativeHistory(request, unifiedSource(), budget)
	if err != nil {
		return nil, err
	}
	// log show walks forward. Examine the closest suffix first, then expand
	// backwards without revisiting events or resetting the total read budget.
	// Reserve delivery time so a slow older slice can leave a partial suffix.
	workTime := unifiedHistoryRun
	if deadline, ok := ctx.Deadline(); ok {
		workTime = min(workTime, time.Until(deadline)-200*time.Millisecond)
	}
	work, cancel := context.WithTimeout(ctx, workTime)
	defer cancel()
	end := request.GetEndUnixNano()
	for _, width := range [...]time.Duration{2 * time.Second, 20 * time.Second, nativelog.MaxHistoryWindow} {
		start := max(request.GetStartUnixNano(), request.GetEndUnixNano()-int64(width))
		first := len(history.result.GetEntries())
		_, err = history.read(
			work,
			unifiedTool,
			unifiedHistoryArgs(start, end),
			start,
			end,
			func(line []byte) (*v1.LogEntry, error) {
				return decodeUnified(line, "")
			},
		)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			if work.Err() != context.DeadlineExceeded || len(history.result.GetEntries()) == 0 {
				return nil, err
			}
			history.result.Truncated = true
		}
		slices.Reverse(history.result.GetEntries()[first:])
		if history.result.GetTruncated() || start == request.GetStartUnixNano() {
			break
		}
		end = start - 1
	}
	slices.Reverse(history.result.GetEntries())
	return history.result, nil
}

func unifiedHistoryArgs(start, end int64) []string {
	// Accept the utility's whole-second envelope and recheck exact native
	// timestamps before retaining any entries from this slice.
	lower := time.Unix(0, start).Unix()
	upper := time.Unix(0, end).Unix() + 1
	return []string{"show", "--start", "@" + strconv.FormatInt(lower, 10), "--end", "@" + strconv.FormatInt(upper, 10),
		styleFlag, ndjsonStyle, colorFlag, colorNone, "--no-pager"}
}

// Subscribe follows default-level and more severe log events. macOS retains
// its native redaction. No durable cursor or continuity is offered.
func Subscribe(ctx context.Context, request *v1.LogSubscribeRequest, emit func(*v1.LogBatch) error) error {
	switch request.GetStartMode() {
	case v1.LogStartMode_LOG_START_MODE_UNSPECIFIED, v1.LogStartMode_LOG_START_MODE_LIVE:
	case v1.LogStartMode_LOG_START_MODE_RECENT_THEN_FOLLOW:
		return extension.Status(v1.Code_UNSUPPORTED, "recent context is not available for unified log streams")
	default:
		return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid log start mode")
	}
	source := request.GetSourceId()
	if source == "" {
		source = unifiedID
	}
	var subsystem string
	predicate := "type == logEvent"
	window := "1s"
	if source != unifiedID {
		var ok bool
		if subsystem, ok = strings.CutPrefix(source, subsystemPrefix); !ok || !validSubsystem(subsystem) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "expected a discovered unified log source ID")
		}
		predicate = predicate + " AND " + subsystemPredicate(subsystem)
		window = "2m"
	}
	// Revalidate against native evidence, not caller-provided predicates or a
	// cache of names observed under a possibly different grant.
	var matched bool
	if err := unifiedSample(ctx, window, predicate, func(event unifiedHeader) bool {
		matched = subsystem == "" || event.Subsystem == subsystem
		return matched
	}); err != nil {
		return err
	}
	if subsystem != "" && !matched {
		return extension.Status(
			v1.Code_NOT_FOUND,
			"no readable event for this subsystem in the last two minutes; refresh log sources",
		)
	}
	lease := nativelog.Lease(request)
	if deadline, ok := ctx.Deadline(); ok {
		lease = min(lease, time.Until(deadline))
	}
	// The utility enforces its own limit if the broker dies without closing it.
	timeout := strconv.FormatInt(int64((max(lease, time.Second)+time.Second-1)/time.Second), 10)
	args := []string{
		"stream",
		styleFlag,
		ndjsonStyle,
		"--level",
		"default",
		"--type",
		"log",
		colorFlag,
		colorNone,
		"--timeout",
		timeout,
	}
	if subsystem != "" {
		args = append(args, "--predicate", subsystemPredicate(subsystem))
	}
	return streamNative(ctx, unifiedTool, args, source, 0, func(line []byte) (*v1.LogEntry, error) {
		return decodeUnified(line, subsystem)
	}, emit)
}

type unifiedHeader struct {
	EventType string `json:"eventType"`
	Finished  int    `json:"finished"`
	Subsystem string `json:"subsystem"`
}

func (h unifiedHeader) valid() bool {
	return h.EventType != "" || h.Finished == 1
}

type unifiedRecord struct {
	unifiedHeader

	Message   string `json:"eventMessage"`
	Timestamp string `json:"timestamp"`
	Level     string `json:"messageType"`
	Process   string `json:"processImagePath"`
}

// decodeUnified returns errSkipRecord for lines that are not log events.
func decodeUnified(line []byte, subsystem string) (*v1.LogEntry, error) {
	if bytes.HasPrefix(line, []byte("Filtering the log data using ")) {
		// The CLI prints a predicate banner before NDJSON even with color off.
		return nil, errSkipRecord
	}
	event, err := parseRecord[unifiedRecord](line)
	if err != nil {
		return nil, err
	}
	if !event.valid() {
		return nil, badRecord()
	}
	switch event.EventType {
	case "lossEvent":
		return nil, extension.Status(v1.Code_DATA_GAP, "macOS reported loss in the unified log stream")
	case "logEvent":
		if subsystem != "" && event.Subsystem != subsystem {
			return nil, extension.Status(
				v1.Code_DATA_GAP,
				"native unified log record did not match the selected subsystem",
			)
		}
	default:
		return nil, errSkipRecord
	}
	var timestamp int64
	if stamp, parseErr := time.Parse(
		"2006-01-02 15:04:05.999999999-0700",
		event.Timestamp,
	); parseErr == nil && stamp.After(time.Unix(0, 0)) &&
		!stamp.After(time.Unix(0, math.MaxInt64)) {
		timestamp = stamp.UnixNano()
	}
	var identifier string
	if event.Process != "" {
		identifier = path.Base(event.Process)
	}
	return limitEntry(&v1.LogEntry{
		TimestampUnixNano: timestamp, RawLevel: event.Level, Severity: unifiedSeverity(event.Level),
		Message: event.Message, Identifier: identifier, Subsystem: event.Subsystem,
	}), nil
}

func unifiedSeverity(level string) v1.LogSeverity {
	switch level {
	case "Debug":
		return v1.LogSeverity_LOG_SEVERITY_DEBUG
	case "Default", "Info", "Release":
		return v1.LogSeverity_LOG_SEVERITY_INFO
	case "Error":
		return v1.LogSeverity_LOG_SEVERITY_ERROR
	case "Fault":
		return v1.LogSeverity_LOG_SEVERITY_CRITICAL
	default:
		return v1.LogSeverity_LOG_SEVERITY_UNSPECIFIED
	}
}

func asciiNameChar(ch rune) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
		ch == '.' || ch == '-' || ch == '_'
}
