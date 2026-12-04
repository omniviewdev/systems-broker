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
	maxSampleRows    = 1024
	maxSampleBytes   = 4 << 20
	sampleTimeout    = 3 * time.Second
	maxNativeRow     = 128 << 10
	batchEntryBudget = nativelog.MaxBatchBytes - (4 << 10) // Leave room for broker framing.
)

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
	cmd.WaitDelay = 500 * time.Millisecond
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
	if err := cmd.Start(); err != nil {
		r.releaseThread()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, extension.Status(v1.Code_UNSUPPORTED, "native log tool is not installed")
		case errors.Is(err, fs.ErrPermission):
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
func sampleNative(ctx context.Context, path string, args []string, visit func([]byte) (bool, error)) (diagnostic string, limited bool, err error) {
	return scanNative(ctx, path, args, &nativeScanBudget{rows: maxSampleRows, bytes: maxSampleBytes}, visit)
}

func scanNative(ctx context.Context, path string, args []string, budget *nativeScanBudget,
	visit func([]byte) (bool, error),
) (diagnostic string, limited bool, err error) {
	work, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()
	r, err := openNative(work, path, args)
	if err != nil {
		return "", false, err
	}
	defer r.close()
	for budget.rows > 0 && budget.bytes > 0 {
		line, err := r.read()
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		if work.Err() != nil {
			return "", false, extension.Status(v1.Code_DEADLINE_EXCEEDED, "native log read exceeded its time limit")
		}
		if errors.Is(err, io.EOF) {
			diagnostic, waitErr := r.wait()
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			if work.Err() != nil {
				return "", false, extension.Status(v1.Code_DEADLINE_EXCEEDED, "native log read exceeded its time limit")
			}
			if permissionDenied(diagnostic) {
				return diagnostic, false, extension.Status(v1.Code_PERMISSION_DENIED, "native log access was denied for the current account")
			}
			if waitErr != nil {
				return diagnostic, false, extension.Status(v1.Code_INTERNAL, "native log read failed")
			}
			return diagnostic, false, nil
		}
		if err != nil {
			return "", false, err
		}
		budget.rows--
		budget.bytes -= len(line)
		if budget.bytes < 0 {
			break
		}
		stop, err := visit(line)
		if err != nil {
			return "", false, err
		}
		if stop {
			break
		}
	}
	return "", true, ctx.Err()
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
	remaining := budget - proto.Size(result) - 2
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

func (h *nativeHistory) read(ctx context.Context, tool string, args []string, start, end int64,
	decode func([]byte) (*v1.LogEntry, error),
) (string, error) {
	diagnostic, limited, err := scanNative(ctx, tool, args, &h.scan, func(line []byte) (bool, error) {
		entry, err := decode(line)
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
		size := protowire.SizeTag(4) + protowire.SizeBytes(proto.Size(entry))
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := emit(&v1.LogBatch{SourceId: source, Started: true, InitialTailEntries: initialTail}); err != nil {
		return err
	}
	var entries []*v1.LogEntry
	var size int
	flush := func() error {
		if len(entries) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		err := emit(&v1.LogBatch{SourceId: source, Entries: entries})
		entries, size = nil, 0
		return err
	}
	for {
		line, readErr := r.read()
		if err := ctx.Err(); err != nil {
			return err
		}
		if readErr != nil {
			if err := flush(); err != nil {
				return err
			}
			if !errors.Is(readErr, io.EOF) {
				return readErr
			}
			diagnostic, _ := r.wait()
			if err := ctx.Err(); err != nil {
				return err
			}
			if permissionDenied(diagnostic) {
				return extension.Status(v1.Code_PERMISSION_DENIED, "native log access was denied for the current account")
			}
			return extension.Status(v1.Code_DATA_GAP, "native log stream ended; continuity is not known")
		}
		entry, err := decode(line)
		if err != nil {
			if emitErr := flush(); emitErr != nil {
				return emitErr
			}
			return err
		}
		if entry != nil {
			entry.IngestedUnixNano = time.Now().UnixNano()
			entrySize := proto.Size(entry) + 4 // Tag and length for a bounded entry.
			if size+entrySize > batchEntryBudget {
				if err := flush(); err != nil {
					return err
				}
			}
			entries = append(entries, entry)
			size += entrySize
		}
		// Batch ready records without waiting to fill a frame on an idle source.
		if len(entries) == nativelog.MaxBatchEntries || !r.bufferedLine() {
			if err := flush(); err != nil {
				return err
			}
		}
	}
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
	entry.Message = limit(entry.Message, nativelog.MaxMessageBytes)
	entry.RawLevel = limit(entry.RawLevel, nativelog.MaxFieldBytes)
	entry.Identifier = limit(entry.Identifier, nativelog.MaxFieldBytes)
	entry.Unit = limit(entry.Unit, nativelog.MaxFieldBytes)
	entry.Subsystem = limit(entry.Subsystem, nativelog.MaxFieldBytes)
	return entry
}

func asciiNameChar(ch rune) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
		ch == '.' || ch == '-' || ch == '_'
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
