//go:build darwin || linux

package logs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxSampleRows     = 1024
	maxSampleBytes    = 4 << 20
	sampleTimeout     = 3 * time.Second
	maxNativeRow      = 128 << 10
	batchFramingBytes = 4 << 10
	nativeWaitDelay   = 500 * time.Millisecond
	// Size of the truncated flag that history results reserve before any record.
	truncatedFlagBytes  = 2
	logEntryFieldNumber = 4
	// Tag and length prefix a bounded entry adds to its encoded size.
	entryPrefixBytes = 4
	batchEntryBudget = nativelog.MaxBatchBytes - batchFramingBytes // Leave room for broker framing.
)

// errSkipRecord marks a native line that is valid but is not a log event.
var errSkipRecord = errors.New("native log line is not an event")

type diagnostics struct {
	prefix [4096]byte
	used   int
}

func (d *diagnostics) Write(data []byte) (int, error) {
	d.used += copy(d.prefix[d.used:], data)
	return len(data), nil
}

type nativeReader struct {
	cmd       *exec.Cmd
	stdout    io.ReadCloser
	output    *bufio.Reader
	stopClose func() bool
	stderr    diagnostics
	waited    bool
}

func openNative(ctx context.Context, path string, args []string) (*nativeReader, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"LC_ALL=C", "SYSTEMD_COLORS=0"}
	cmd.SysProcAttr = nativeProcAttr()
	cmd.WaitDelay = nativeWaitDelay
	r := &nativeReader{cmd: cmd}
	cmd.Stderr = &r.stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, extension.Status(v1.Code_INTERNAL, "cannot open native log output")
	}
	if cmd.SysProcAttr != nil {
		// Linux parent-death signaling follows the thread that created the
		// child. Keep it until Wait so thread retirement cannot kill a reader.
		runtime.LockOSThread()
	}
	if startErr := cmd.Start(); startErr != nil {
		r.releaseThread()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		switch {
		case errors.Is(startErr, fs.ErrNotExist):
			return nil, extension.Status(v1.Code_UNSUPPORTED, "native log tool is not installed")
		case errors.Is(startErr, fs.ErrPermission):
			return nil, extension.Status(v1.Code_PERMISSION_DENIED, "cannot execute the native log tool")
		default:
			return nil, extension.Status(v1.Code_INTERNAL, "cannot start the native log tool")
		}
	}
	r.stdout = stdout
	r.output = bufio.NewReaderSize(stdout, maxNativeRow)
	// Closing this pipe also unblocks a read if the writing end outlives the process.
	r.stopClose = context.AfterFunc(ctx, func() { _ = stdout.Close() })
	return r, nil
}

func (r *nativeReader) read() ([]byte, error) {
	line, err := r.output.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, extension.Status(v1.Code_DATA_GAP, "native log record exceeds the read limit")
	}
	if errors.Is(err, io.EOF) && len(line) != 0 {
		err = nil
	} else if err != nil && !errors.Is(err, io.EOF) {
		return nil, extension.Status(v1.Code_DATA_GAP, "cannot read native log output")
	}
	return line, err
}

func (r *nativeReader) bufferedLine() bool {
	unread, _ := r.output.Peek(r.output.Buffered())
	return bytes.IndexByte(unread, '\n') >= 0
}

func (r *nativeReader) wait() (string, error) {
	r.waited = true
	err := r.cmd.Wait()
	r.stopClose()
	r.releaseThread()
	// Diagnostics are used only to choose a safe status, never as records or error text.
	return strings.ToLower(string(r.stderr.prefix[:r.stderr.used])), err
}

func (r *nativeReader) releaseThread() {
	if r.cmd.SysProcAttr != nil {
		runtime.UnlockOSThread()
	}
}

func (r *nativeReader) close() {
	if !r.waited {
		_ = r.cmd.Process.Kill()
		_ = r.stdout.Close()
		_, _ = r.wait()
	}
}

func permissionDenied(diagnostic string) bool {
	return strings.Contains(diagnostic, "permission denied") ||
		strings.Contains(diagnostic, "insufficient permissions") ||
		strings.Contains(diagnostic, "operation not permitted") ||
		strings.Contains(diagnostic, "not authorized") ||
		strings.Contains(diagnostic, "requires root") ||
		strings.Contains(diagnostic, "while sandboxed")
}

type nativeScanBudget struct {
	rows, bytes int
}

// sampleNative stops at a satisfied visitor or a read bound. limited means
// the scan did not establish native EOF.
func sampleNative(
	ctx context.Context,
	path string,
	args []string,
	visit func([]byte) (bool, error),
) (string, bool, error) {
	return scanNative(ctx, path, args, &nativeScanBudget{rows: maxSampleRows, bytes: maxSampleBytes}, visit)
}

func scanNative(ctx context.Context, path string, args []string, budget *nativeScanBudget,
	visit func([]byte) (bool, error),
) (string, bool, error) {
	work, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()
	r, err := openNative(work, path, args)
	if err != nil {
		return "", false, err
	}
	defer r.close()
	for budget.rows > 0 && budget.bytes > 0 {
		line, readErr := r.read()
		if err = nativeInterruption(ctx, work); err != nil {
			return "", false, err
		}
		if errors.Is(readErr, io.EOF) {
			diagnostic, finishErr := finishNativeScan(ctx, work, r)
			return diagnostic, false, finishErr
		}
		if readErr != nil {
			return "", false, readErr
		}
		budget.rows--
		budget.bytes -= len(line)
		if budget.bytes < 0 {
			break
		}
		stop, readErr := visit(line)
		if readErr != nil {
			return "", false, readErr
		}
		if stop {
			break
		}
	}
	return "", true, ctx.Err()
}

// nativeInterruption reports the caller's cancellation, or the scan's own
// time limit, when either has ended the scan.
func nativeInterruption(ctx, work context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if work.Err() != nil {
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "native log read exceeded its time limit")
	}
	return nil
}

// finishNativeScan reaps the native tool after its output ended and maps its
// outcome, with the diagnostic that it wrote, to the scan result.
func finishNativeScan(ctx, work context.Context, r *nativeReader) (string, error) {
	diagnostic, waitErr := r.wait()
	if err := nativeInterruption(ctx, work); err != nil {
		return "", err
	}
	if permissionDenied(diagnostic) {
		return diagnostic, extension.Status(
			v1.Code_PERMISSION_DENIED,
			"native log access was denied for the current account",
		)
	}
	if waitErr != nil {
		return diagnostic, extension.Status(v1.Code_INTERNAL, "native log read failed")
	}
	return diagnostic, nil
}

type nativeHistory struct {
	result         *v1.LogHistoryResult
	entries, bytes int
	scan           nativeScanBudget
}

func newNativeHistory(request *v1.LogHistoryRequest, source *v1.LogSource, budget int) (*nativeHistory, error) {
	result := &v1.LogHistoryResult{
		Source: source, StartUnixNano: request.GetStartUnixNano(), EndUnixNano: request.GetEndUnixNano(),
	}
	// Reserve room for the truncated flag before reading a single record.
	remaining := budget - proto.Size(result) - truncatedFlagBytes
	if remaining < 0 {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native log history scope exceeds the response budget")
	}
	return &nativeHistory{
		result: result, entries: nativelog.HistoryEntries(request), bytes: remaining,
		scan: nativeScanBudget{rows: maxSampleRows, bytes: maxSampleBytes},
	}, nil
}

func readNativeHistory(ctx context.Context, tool string, args []string, request *v1.LogHistoryRequest,
	source *v1.LogSource, budget int, decode func([]byte) (*v1.LogEntry, error),
) (*v1.LogHistoryResult, string, error) {
	history, err := newNativeHistory(request, source, budget)
	if err != nil {
		return nil, "", err
	}
	diagnostic, err := history.read(ctx, tool, args, request.GetStartUnixNano(), request.GetEndUnixNano(), decode)
	if err != nil {
		return nil, diagnostic, err
	}
	return history.result, diagnostic, nil
}

// decodeNativeLine decodes one line. A decoder reports errSkipRecord for a
// line that is not an entry, which yields no entry and no error.
func decodeNativeLine(decode func([]byte) (*v1.LogEntry, error), line []byte) (*v1.LogEntry, error) {
	entry, err := decode(line)
	if errors.Is(err, errSkipRecord) {
		return entry, nil
	}
	return entry, err
}

func (h *nativeHistory) read(ctx context.Context, tool string, args []string, start, end int64,
	decode func([]byte) (*v1.LogEntry, error),
) (string, error) {
	diagnostic, limited, err := scanNative(ctx, tool, args, &h.scan, func(line []byte) (bool, error) {
		entry, err := decodeNativeLine(decode, line)
		if err != nil || entry == nil {
			return false, err
		}
		stamp := entry.GetTimestampUnixNano()
		if stamp == 0 {
			return false, extension.Status(v1.Code_DATA_GAP, "native log history entry has no trustworthy timestamp")
		}
		if stamp < start || stamp > end {
			return false, nil
		}
		if h.entries == 0 {
			return true, nil
		}
		entry.IngestedUnixNano = time.Now().UnixNano()
		size := protowire.SizeTag(logEntryFieldNumber) + protowire.SizeBytes(proto.Size(entry))
		if size > h.bytes {
			return true, nil
		}
		h.entries--
		h.bytes -= size
		h.result.Entries = append(h.result.Entries, entry)
		return false, nil
	})
	h.result.Truncated = limited
	return diagnostic, err
}

func streamNative(ctx context.Context, path string, args []string, source string, initialTail uint32,
	decode func([]byte) (*v1.LogEntry, error), emit func(*v1.LogBatch) error,
) error {
	r, err := openNative(ctx, path, args)
	if err != nil {
		return err
	}
	defer r.close()
	if errErr := ctx.Err(); errErr != nil {
		return errErr
	}
	if emitErr := emit(&v1.LogBatch{SourceId: source, Started: true, InitialTailEntries: initialTail}); emitErr != nil {
		return emitErr
	}
	batch := logBatcher{ctx: ctx, emit: emit, source: source}
	for {
		line, readErr := r.read()
		if errErr := ctx.Err(); errErr != nil {
			return errErr
		}
		if readErr != nil {
			return batch.flushThen(func() error { return nativeStreamEnd(ctx, r, readErr) })
		}
		entry, decodeErr := decodeNativeLine(decode, line)
		if decodeErr != nil {
			return batch.flushThen(func() error { return decodeErr })
		}
		if flushErr := batch.add(entry); flushErr != nil {
			return flushErr
		}
		// Batch ready records without waiting to fill a frame on an idle source.
		if len(batch.entries) == nativelog.MaxBatchEntries || !r.bufferedLine() {
			if flushErr := batch.flush(); flushErr != nil {
				return flushErr
			}
		}
	}
}

// logBatcher collects stream entries into frames that fit the batch budget.
type logBatcher struct {
	ctx     context.Context
	emit    func(*v1.LogBatch) error
	source  string
	entries []*v1.LogEntry
	size    int
}

func (b *logBatcher) flush() error {
	if len(b.entries) == 0 {
		return nil
	}
	if errErr := b.ctx.Err(); errErr != nil {
		return errErr
	}
	emitErr := b.emit(&v1.LogBatch{SourceId: b.source, Entries: b.entries})
	b.entries, b.size = nil, 0
	return emitErr
}

// flushThen emits the collected entries, then returns what next reports. A
// failed flush is reported instead of next, which is not called.
func (b *logBatcher) flushThen(next func() error) error {
	if err := b.flush(); err != nil {
		return err
	}
	return next()
}

// add appends an entry, flushing first when it would overflow the frame. A nil
// entry is a record that the decoder skipped.
func (b *logBatcher) add(entry *v1.LogEntry) error {
	if entry == nil {
		return nil
	}
	entry.IngestedUnixNano = time.Now().UnixNano()
	entrySize := proto.Size(entry) + entryPrefixBytes
	if b.size+entrySize > batchEntryBudget {
		if err := b.flush(); err != nil {
			return err
		}
	}
	b.entries = append(b.entries, entry)
	b.size += entrySize
	return nil
}

// nativeStreamEnd maps the end of a native stream to its error. A stream never
// ends cleanly, because its continuity cannot be known after it stops.
func nativeStreamEnd(ctx context.Context, r *nativeReader, readErr error) error {
	if !errors.Is(readErr, io.EOF) {
		return readErr
	}
	diagnostic, _ := r.wait()
	if errErr := ctx.Err(); errErr != nil {
		return errErr
	}
	if permissionDenied(diagnostic) {
		return extension.Status(
			v1.Code_PERMISSION_DENIED,
			"native log access was denied for the current account",
		)
	}
	return extension.Status(v1.Code_DATA_GAP, "native log stream ended; continuity is not known")
}

func limitEntry(entry *v1.LogEntry) *v1.LogEntry {
	limit := func(text string, maxBytes int) string {
		if len(text) <= maxBytes {
			return text
		}
		entry.Truncated = true
		end := maxBytes
		for !utf8.RuneStart(text[end]) {
			end--
		}
		return strings.Clone(text[:end])
	}
	entry.Message = limit(entry.GetMessage(), nativelog.MaxMessageBytes)
	entry.RawLevel = limit(entry.GetRawLevel(), nativelog.MaxFieldBytes)
	entry.Identifier = limit(entry.GetIdentifier(), nativelog.MaxFieldBytes)
	entry.Unit = limit(entry.GetUnit(), nativelog.MaxFieldBytes)
	entry.Subsystem = limit(entry.GetSubsystem(), nativelog.MaxFieldBytes)
	return entry
}

func parseRecord[T any](line []byte) (T, error) {
	var record T
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' || json.Unmarshal(line, &record) != nil {
		return record, badRecord()
	}
	return record, nil
}

func badRecord() error {
	return extension.Status(v1.Code_DATA_GAP, "native log output was not a valid structured record")
}
