package bootstrap

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultUploadIdle    = 30 * time.Second
	defaultUploadTimeout = 15 * time.Minute
	defaultVerifyTimeout = 2 * time.Minute
	minUploadIdle        = 50 * time.Millisecond
	maxUploadIdle        = 10 * time.Minute
	maxUploadTimeout     = time.Hour
	// pauseTicks is how many watchdog intervals late a tick must come before
	// the process is taken to have been frozen (suspended, stopped).
	pauseTicks = 10
	// rateWindow is the span that Progress.Rate averages over.
	rateWindow = 10 * time.Second
	// meterEvery is how often a progress line is taken into the meter and reported.
	meterEvery = 100 * time.Millisecond
	// gzipCacheName prefixes the compressed form kept next to the artifact.
	gzipCacheName = ".sb-gzip-v1-"
	// gzipWorthwhilePercent: a compressed form of at least this share of the
	// artifact is not worth the node's work; the raw bytes go instead.
	gzipWorthwhilePercent = 95
)

// Phase is a step of a deployment that [Progress] reports.
type Phase string

const (
	// PhaseConnecting covers the exec lane, discovery and the node's checks.
	PhaseConnecting Phase = "connecting"
	// PhaseUploading is the artifact on its way; Sent counts the bytes that
	// arrived on the node.
	PhaseUploading Phase = "uploading"
	// PhaseVerifying is the node unpacking and checking the artifact.
	PhaseVerifying Phase = "verifying"
)

// Progress is what [ExecOptions.OnProgress] receives. Sent counts bytes that
// ARRIVED on the node, as the node reported them, never bytes that only
// entered the local send window. It never exceeds Total.
type Progress struct {
	Phase Phase
	// Sent and Total are bytes of the upload form: the gzip stream when
	// Compressed, else the artifact itself.
	Sent, Total int64
	// Rate is bytes per second that arrived over the last seconds.
	Rate       float64
	Compressed bool
}

// FailureKind names a true cause of a failed deployment. The node only ever
// supplies a short code, which is mapped here; its text is never used.
type FailureKind string

const (
	// FailStalled means the file on the node did not grow within the idle limit.
	FailStalled FailureKind = "stalled"
	// FailTooSlow means the upload kept going but did not end within its absolute limit.
	FailTooSlow FailureKind = "too_slow"
	// FailConnectionLost means the exec lane ended while the deployment ran.
	FailConnectionLost FailureKind = "connection_lost"
	// FailNoDeployDir means no directory that the account owns, that is trusted and
	// that allows running programs (for instance every one is mounted noexec).
	FailNoDeployDir FailureKind = "no_deploy_dir"
	// FailNoSpace means the node reported that writing the broker found no space.
	FailNoSpace FailureKind = "no_space"
	// FailWrite means the node could not write the broker, and not for lack of space.
	FailWrite FailureKind = "write_failed"
	// FailIntegrity means the node's copy differs in size or SHA-256 from the manifest.
	FailIntegrity FailureKind = "integrity"
	// FailMissingTool means a utility that the deployment needs is not on the node.
	FailMissingTool FailureKind = "missing_tool"
	// FailUnsafe means a directory the deployment would use is not private to the account.
	FailUnsafe FailureKind = "unsafe_directory"
	// FailCache means the node refused the optional cache directory.
	FailCache FailureKind = "cache"
	// FailRemote means the node's script stopped with a code that has no kind here.
	FailRemote FailureKind = "remote"
	// FailCheckSlow means every byte arrived, and the node did not finish unpacking,
	// hashing and starting within VerifyTimeout. A node that is busy may need
	// longer; the same upload again would not help.
	FailCheckSlow FailureKind = "check_slow"
	// FailKeptSlow means the node needed longer than VerifyTimeout to check its kept
	// copy. Nothing was uploaded, so trying again costs no upload.
	FailKeptSlow FailureKind = "kept_check_slow"
	// FailSuspended means this computer was suspended or frozen during the upload,
	// which is not the link's doing.
	FailSuspended FailureKind = "suspended"
	// FailBrokerExited means the broker process ended before the start was
	// done. ExitStatus and StderrTail say how and with what last words.
	FailBrokerExited FailureKind = "broker_exited"
)

// Failure is a deployment failure with a true cause. It is the Err of an
// [*Error]. Sent and Total are upload bytes (see [Progress]); both are zero
// when the failure came before an upload began.
//
//nolint:errname // Failure is the documented public name; it is reported as the cause of *Error.
type Failure struct {
	Kind FailureKind
	// Tool names the missing utility for FailMissingTool, from a fixed list.
	Tool        string
	Sent, Total int64
	Elapsed     time.Duration
	// Limit is the idle or absolute limit that ended the upload.
	Limit time.Duration
	// Block is not used since 0.4.1: the node reports the size of its file, not
	// blocks, and the words do not name one. The field stays so that callers still build.
	Block int64
	// ExitStatus is the exit status of the broker for FailBrokerExited, as the
	// node's shell reports it (128 plus the signal for a kill); -1 when the node
	// did not say.
	ExitStatus int
	// StderrTail is the last words of the broker's stderr for FailBrokerExited,
	// cleaned of control characters and escape sequences and bounded.
	StderrTail string
	// Held is how long the caller's UploadWriter held the upload back, when the
	// upload did not finish within its limit: that time counts into it.
	Held time.Duration
	// Compressed says that the upload was a gzip stream.
	Compressed bool
	Err        error
}

func (f *Failure) Error() string {
	progress := ""
	if f.Total > 0 {
		progress = fmt.Sprintf(" (%d of %d bytes in %s)", f.Sent, f.Total, f.Elapsed.Round(time.Millisecond))
	}
	switch f.Kind {
	case FailBrokerExited:
		return brokerExitWords(f)
	case FailStalled:
		return fmt.Sprintf("upload stalled: no data arrived within %s%s", f.Limit, progress)
	case FailTooSlow:
		text := fmt.Sprintf("upload too slow: it did not finish within %s%s", f.Limit, progress)
		if f.Held >= time.Second {
			text += fmt.Sprintf("; the caller held it back for %s of that time", f.Held.Round(time.Second))
		}
		return text
	case FailCheckSlow:
		return fmt.Sprintf(
			"all bytes arrived%s but the node needed longer than %s to check the program",
			progress,
			f.Limit,
		)
	case FailKeptSlow:
		return fmt.Sprintf("the node needed longer than %s to check the broker it kept", f.Limit)
	case FailSuspended:
		return "this computer was suspended during the upload" + progress
	case FailConnectionLost:
		text := "connection to the node ended" + progress
		if f.Err != nil {
			text += ": " + f.Err.Error()
		}
		return text
	case FailNoDeployDir:
		return "no trusted writable deployment directory that allows running programs"
	case FailNoSpace:
		return "no space left on the node" + progress
	case FailWrite:
		return "the node could not write the broker" + progress
	case FailIntegrity:
		return "remote artifact size or SHA256 mismatch" + progress
	case FailMissingTool:
		return "a utility the deployment needs is missing on the node: " + f.Tool
	case FailUnsafe:
		return "a deployment directory on the node is not private to the account"
	case FailCache:
		return "the node refused the cache directory"
	case FailRemote:
		return "the node's deployment stopped" + progress
	default:
		return "the node's deployment stopped" + progress
	}
}

func (f *Failure) Unwrap() error { return f.Err }

// Link reports whether the failure is of the network (stalled, too slow, lost):
// a later try over a better link may pass. Every other kind repeats.
func (f *Failure) Link() bool {
	return f.Kind == FailStalled || f.Kind == FailTooSlow || f.Kind == FailConnectionLost
}

// nodeTools are the utilities that the deployment script names in a TOOL
// failure; any other name from the node is dropped.
//
//nolint:gochecknoglobals // Immutable allow-list of tool names that a node may name.
var nodeTools = map[string]bool{
	"find": true, "mkdir": true, "chmod": true, "mv": true, "rm": true, "wc": true, "head": true,
	"timeout": true, "ps": true, "ln": true, "cat": true, "sleep": true, "sha256sum": true,
	"shasum": true, "df": true,
}

//nolint:gochecknoglobals // Immutable code-to-kind table, read only by parseFailure.
var nodeFailureKinds = map[string]FailureKind{
	"NODIR": FailNoDeployDir, codeNoSpace: FailNoSpace, codeWrite: FailWrite, "INTEGRITY": FailIntegrity,
	"TOOL": FailMissingTool, codeUnsafe: FailUnsafe, "CACHE": FailCache, "STALL": FailStalled,
	"CLOSED": FailConnectionLost,
}

// parseFailure reads "SB1 FAIL <token> <CODE> [<tool>]". ok is false for a line
// that is not a failure of this session or is malformed.
func parseFailure(line, token string) (*Failure, bool) {
	rest, found := strings.CutPrefix(line, "SB1 FAIL "+token+" ")
	if !found {
		return nil, false
	}
	fields := strings.Split(rest, " ")
	if len(fields) < 1 || len(fields) > stallFields || len(fields[0]) < 3 || len(fields[0]) > 12 {
		return nil, false
	}
	for _, r := range fields[0] {
		if r < 'A' || r > 'Z' {
			return nil, false
		}
	}
	kind, known := nodeFailureKinds[fields[0]]
	if !known {
		kind = FailRemote
	}
	failure := &Failure{Kind: kind}
	if len(fields) == stallFields {
		return parseStall(failure, fields)
	}
	if len(fields) == failureFieldsWithTool {
		if kind != FailMissingTool || !nodeTools[fields[1]] {
			return nil, false
		}
		failure.Tool = fields[1]
	}
	if kind == FailMissingTool && failure.Tool == "" {
		return nil, false
	}
	return failure, true
}

// parseStall reads "STALL <limit seconds> <block bytes>": the node's own limit
// and the size of the block that did not arrive, as the node knew them.
func parseStall(failure *Failure, fields []string) (*Failure, bool) {
	seconds, okLimit := stallNumber(fields[1])
	block, okBlock := stallNumber(fields[2])
	if failure.Kind != FailStalled || !okLimit || !okBlock || seconds == 0 {
		return nil, false
	}
	failure.Limit, failure.Block = time.Duration(seconds)*time.Second, block
	return failure, true
}

// stallNumber reads up to nine decimal digits.
func stallNumber(text string) (int64, bool) {
	if len(text) == 0 || len(text) > stallDigits {
		return 0, false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(text, 10, 64)
	return n, err == nil
}

// watchdog ends a deployment whose limits ran out. One limit is an idle limit
// that progress renews; the other is absolute. It reads a monotonic clock, and
// a tick that comes far later than due means that the process was frozen: the
// frozen time is forgiven, so a suspended computer does not read as a stalled link.
type watchdog struct {
	cancel   context.CancelCauseFunc
	now      func() time.Time
	interval time.Duration
	stop     chan struct{}
	once     sync.Once

	// frozen is set once a freeze was forgiven: the process was suspended.
	frozen atomic.Bool
	// held counts the holders of the idle clock: while the upload's own
	// writer (a pacing writer of a scheduler) holds it, waiting is not the
	// link's silence.
	held atomic.Int32

	mu        sync.Mutex
	limit     time.Duration
	cause     func() error
	since     time.Time
	hardAt    time.Time
	hardCause func() error
}

// hold stops the idle clock until release; it is for the time that the
// upload's own writer waits.
func (w *watchdog) hold()    { w.held.Add(1) }
func (w *watchdog) release() { w.held.Add(-1) }

func newWatchdog(cancel context.CancelCauseFunc, now func() time.Time, interval time.Duration) *watchdog {
	w := &watchdog{cancel: cancel, now: now, interval: interval, stop: make(chan struct{})}
	go w.run()
	return w
}

func (w *watchdog) run() {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	last := w.now()
	for {
		select {
		case <-w.stop:
			return
		case <-ticker.C:
		}
		now := w.now()
		w.mu.Lock()
		if frozen := now.Sub(last) - w.interval; frozen > pauseTicks*w.interval {
			w.since = w.since.Add(frozen)
			w.frozen.Store(true)
			if !w.hardAt.IsZero() {
				w.hardAt = w.hardAt.Add(frozen)
			}
		}
		if w.held.Load() > 0 {
			w.since = w.since.Add(now.Sub(last))
		}
		last = now
		var cause func() error
		switch {
		case w.limit > 0 && now.Sub(w.since) >= w.limit:
			cause = w.cause
		case !w.hardAt.IsZero() && !now.Before(w.hardAt):
			cause = w.hardCause
		}
		w.mu.Unlock()
		if cause != nil {
			w.cancel(cause())
			return
		}
	}
}

// arm starts an idle limit now; zero removes it.
func (w *watchdog) arm(limit time.Duration, cause func() error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.limit, w.cause, w.since = limit, cause, w.now()
}

// touch renews the idle limit: progress was seen.
func (w *watchdog) touch() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.since = w.now()
}

// absolute sets the limit on the whole upload from now; zero removes it.
func (w *watchdog) absolute(limit time.Duration, cause func() error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if limit <= 0 {
		w.hardAt, w.hardCause = time.Time{}, nil
		return
	}
	w.hardAt, w.hardCause = w.now().Add(limit), cause
}

func (w *watchdog) close() { w.once.Do(func() { close(w.stop) }) }

func deadlineCause() error { return context.DeadlineExceeded }

// rateMeter averages arrival over the last rateWindow.
type rateMeter struct {
	times []time.Time
	bytes []int64
}

func (m *rateMeter) add(now time.Time, sent int64) float64 {
	m.times, m.bytes = append(m.times, now), append(m.bytes, sent)
	drop := 0
	for drop+1 < len(m.times) && now.Sub(m.times[drop+1]) >= rateWindow {
		drop++
	}
	if drop > 0 {
		m.times, m.bytes = m.times[drop:], m.bytes[drop:]
	}
	span := now.Sub(m.times[0])
	if span < 100*time.Millisecond {
		return 0
	}
	return float64(sent-m.bytes[0]) / span.Seconds()
}

// upload is the state of one artifact upload.
type upload struct {
	c           *Connection
	o           *normalizedOptions
	total       int64
	progressive bool
	compressed  bool
	began       time.Time
	entered     atomic.Int64
	arrived     atomic.Int64
	copyDone    chan error
	// release gives back the place that BeforeUpload took; it is safe to call twice.
	release func()

	// held is the time that UploadWriter held the upload back, in nanoseconds,
	// and holdingSince the start of a hold that is going on (zero when none),
	// in nanoseconds of the monotonic clock since began.
	held         atomic.Int64
	holdingSince atomic.Int64

	mu        sync.Mutex
	meter     rateMeter
	metered   time.Time
	verifying bool

	// arrivals is the writer of UploadWriter when it wants the counts of the node.
	arrivals arrivals
}

// arrivals is a writer of UploadWriter that is told each count of bytes that arrived on the node,
// when the count comes: the node's file is the truth about what the link delivered, so a link
// scheduler can take its throughput from it.
type arrivals interface{ Arrived(sent int64) }

func (u *upload) failure(kind FailureKind, limit time.Duration, err error) *Failure {
	return &Failure{
		Kind: kind, Sent: u.arrived.Load(), Total: u.total, Elapsed: time.Since(u.began),
		Limit: limit, Compressed: u.compressed, Held: u.heldFor(), Err: err,
	}
}

// stallFailure is the failure of an upload whose file did not grow in time.
func (u *upload) stallFailure() error {
	return u.failure(FailStalled, u.o.UploadIdleTimeout, nil)
}

func (u *upload) report(phase Phase, sent int64, rate float64) {
	if u.o.OnProgress != nil {
		u.o.OnProgress(Progress{Phase: phase, Sent: sent, Total: u.total, Rate: rate, Compressed: u.compressed})
	}
}

// begin starts the clocks of an upload.
func (u *upload) begin() {
	u.began = time.Now()
	u.c.wd.arm(u.o.UploadIdleTimeout, func() error { return u.stallFailure() })
	limit := u.o.UploadTimeout
	u.c.wd.absolute(limit, func() error { return u.failure(FailTooSlow, limit, nil) })
	u.mu.Lock()
	u.meter.add(u.began, 0)
	u.mu.Unlock()
	u.report(PhaseUploading, 0, 0)
}

// advance takes a count of bytes that arrived on the node. It returns false for
// a count that cannot be true: smaller than before, above the total, or above
// the bytes that the client has handed to the channel.
func (u *upload) advance(sent int64) bool {
	last := u.arrived.Load()
	if sent < last || sent > u.total || sent > u.entered.Load() {
		return false
	}
	if sent == last {
		return true
	}
	now := time.Now()
	u.arrived.Store(sent)
	if u.arrivals != nil {
		u.arrivals.Arrived(sent)
	}
	// Data reached the node again: a freeze that was forgiven is over.
	u.c.wd.frozen.Store(false)
	u.c.wd.touch()
	u.mu.Lock()
	// The newest count is kept in arrived; the meter and the caller's callback
	// see one every meterEvery, so that a flood of lines costs almost nothing.
	if sent != u.total && now.Sub(u.metered) < meterEvery {
		u.mu.Unlock()
		return true
	}
	u.metered = now
	rate := u.meter.add(now, sent)
	u.mu.Unlock()
	if sent == u.total {
		u.finish()
		return true
	}
	u.report(PhaseUploading, sent, rate)
	return true
}

// finish ends the upload's own limits: the node checks what it got.
func (u *upload) finish() {
	u.mu.Lock()
	u.verifying = true
	u.mu.Unlock()
	u.release()
	u.c.wd.absolute(0, nil)
	limit := u.o.VerifyTimeout
	u.c.wd.arm(limit, func() error { return u.failure(FailCheckSlow, limit, nil) })
	u.report(PhaseVerifying, u.total, 0)
}

func (u *upload) isVerifying() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.verifying
}

// beginHold notes that the caller's writer holds the upload back from now on.
func (u *upload) beginHold() { u.holdingSince.Store(int64(time.Since(u.began)) + 1) }

// endHold adds the hold that was going on to the time held.
func (u *upload) endHold() {
	if since := u.holdingSince.Swap(0); since != 0 {
		u.held.Add(int64(time.Since(u.began)) + 1 - since)
	}
}

// heldFor is the time that the caller's writer held the upload back, with a
// hold that is going on.
func (u *upload) heldFor() time.Duration {
	held := u.held.Load()
	if since := u.holdingSince.Load(); since != 0 {
		held += int64(time.Since(u.began)) + 1 - since
	}
	return time.Duration(held)
}

// enteredWriter counts bytes handed to the exec channel: an upper bound of
// what can have arrived on the node.
type enteredWriter struct {
	w io.Writer
	u *upload
}

func (e *enteredWriter) Write(p []byte) (int, error) {
	e.u.entered.Add(int64(len(p)))
	// Waiting for the channel is the link's; the wrapper that holds the clock
	// for a pacing writer gives it back here.
	e.u.c.wd.release()
	defer e.u.c.wd.hold()
	// What the caller's wrapper spent before it gave the bytes to the channel
	// was its own; the channel's time is the link's.
	e.u.endHold()
	defer e.u.beginHold()
	return e.w.Write(p)
}

const (
	// stallFields: the code, the limit in seconds and the size of the block in
	// bytes (always zero now: the node reports the file's size, not blocks).
	stallFields = 3
	stallDigits = 9
	// failureFieldsWithTool: the code and the name of the missing tool.
	failureFieldsWithTool = 2
	privateFileMode       = 0o600
	groupOtherWrite       = 0o022
	// codeNoSpace and codeUnsafe are node codes that two tables here and in kept.go name.
	codeNoSpace = "NOSPACE"
	codeUnsafe  = "UNSAFE"
	codeWrite   = "WRITE"
)

// heldWriter wraps the program's writer: the time it waits is its own, not
// the link's, so the idle clock is held, except while the channel takes bytes.
type heldWriter struct {
	w io.Writer
	u *upload
}

func (h *heldWriter) Write(p []byte) (int, error) {
	h.u.c.wd.hold()
	defer h.u.c.wd.release()
	h.u.beginHold()
	defer h.u.endHold()
	return h.w.Write(p)
}

// acceptedWriter stands in for node progress when the node reports none
// (Windows): a byte counts as arrived once the channel took it.
type acceptedWriter struct {
	w io.Writer
	u *upload
}

func (a *acceptedWriter) Write(p []byte) (int, error) {
	n, err := a.w.Write(p)
	if n > 0 {
		a.u.arrived.Add(int64(n))
		a.u.c.wd.touch()
		a.u.mu.Lock()
		rate := a.u.meter.add(time.Now(), a.u.arrived.Load())
		a.u.mu.Unlock()
		a.u.report(PhaseUploading, a.u.arrived.Load(), rate)
	}
	return n, err
}

// compressing serializes the making of the compressed form within a process.
//
//nolint:gochecknoglobals // One mutex per process: the compressed form is a file that all connections share.
var compressing sync.Mutex

// compressedArtifact returns the gzip form of the artifact, made once and kept
// next to it, or nil when it would not save enough. The kept file is used only
// when it unpacks to exactly the manifest's size and SHA-256, so a file that a
// crash cut or another program replaced is made anew. When the directory cannot
// take the file, the form is made in memory.
func compressedArtifact(ctx context.Context, directory string, artifact *Artifact, raw *os.File) ([]byte, error) {
	root, err := os.OpenRoot(directory)
	if err == nil {
		defer root.Close()
	} else {
		root = nil
	}
	name := gzipCacheName + artifact.SHA256
	if data, ok := readKeptGzip(root, name, artifact); ok {
		return data, nil
	}
	compressing.Lock()
	defer compressing.Unlock()
	removeStaleGzipTemps(root)
	if data, ok := readKeptGzip(root, name, artifact); ok {
		return data, nil
	}
	if _, err = raw.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err = io.Copy(writer, &contextReader{ctx: ctx, reader: io.LimitReader(raw, artifact.Size)}); err != nil {
		return nil, err
	}
	if err = writer.Close(); err != nil {
		return nil, err
	}
	if _, err = raw.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if int64(buffer.Len())*100 >= artifact.Size*gzipWorthwhilePercent {
		return nil, nil
	}
	storeGzip(root, name, buffer.Bytes())
	return buffer.Bytes(), nil
}

func readKeptGzip(root *os.Root, name string, artifact *Artifact) ([]byte, bool) {
	if root == nil {
		return nil, false
	}
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > artifact.Size {
		return nil, false
	}
	// Windows has no mode bits for others (a file always reads as 0666); its
	// directory is private by its ACL.
	if runtime.GOOS != "windows" && info.Mode().Perm()&groupOtherWrite != 0 {
		return nil, false
	}
	data, err := root.ReadFile(name)
	if err != nil || int64(len(data)) != info.Size() {
		return nil, false
	}
	// The sum was written after the file, through a rename: a file that a crash
	// cut, or that another program replaced, does not match it. It was made
	// from a stream that unpacked to the artifact, so the unpacking is not
	// repeated at every start.
	sum, err := root.ReadFile(name + ".sum")
	digest := sha256.Sum256(data)
	if err != nil || strings.TrimSpace(string(sum)) != hex.EncodeToString(digest[:]) {
		return nil, false
	}
	return data, true
}

// unpacksTo reports whether the gzip stream data unpacks to exactly the
// artifact's size and SHA-256.
func unpacksTo(data []byte, artifact *Artifact) bool {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return false
	}
	hash := sha256.New()
	count, err := io.Copy(hash, io.LimitReader(reader, artifact.Size+1))
	return err == nil && count == artifact.Size && hex.EncodeToString(hash.Sum(nil)) == artifact.SHA256
}

// removeStaleGzipTemps removes the temporary files of a compression that a
// crash cut, when they are a day old.
func removeStaleGzipTemps(root *os.Root) {
	if root == nil {
		return
	}
	dir, err := root.Open(".")
	if err != nil {
		return
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), gzipCacheName+"tmp-") {
			continue
		}
		if info, infoErr := entry.Info(); infoErr == nil && info.Mode().IsRegular() &&
			time.Since(info.ModTime()) > 24*time.Hour {
			_ = root.Remove(entry.Name())
		}
	}
}

// storeGzip writes the kept form through a private temporary name and a
// rename, so that no reader sees half a file. A failure costs only the next
// start its compression.
func storeGzip(root *os.Root, name string, data []byte) {
	if root == nil {
		return
	}
	digest := sha256.Sum256(data)
	_ = root.Remove(name + ".sum")
	if writeAtomic(root, name, data) {
		writeAtomic(root, name+".sum", []byte(hex.EncodeToString(digest[:])+"\n"))
	}
}

// waitForPlace waits, with the upload's own limits off, for the place that
// BeforeUpload gives. The node does not limit that wait: its idle limit starts
// with the first byte.
func (u *upload) waitForPlace(ctx context.Context) *Error {
	if u.o.BeforeUpload == nil {
		return nil
	}
	u.c.wd.arm(0, nil)
	// Nothing is written while the start waits, so a connection that dies is
	// found by the end of the session.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-u.c.waited:
			u.c.abort(&Failure{Kind: FailConnectionLost, Err: u.c.waitErr})
		case <-stop:
		}
	}()
	release, err := u.o.BeforeUpload(ctx)
	if err != nil {
		return failedStage(ctx, "upload", err)
	}
	var once sync.Once
	u.release = func() { once.Do(release) }
	return nil
}

// describe adds what the upload knows to a failure that the node reported.
func (u *upload) describe(failure *Failure) {
	failure.Sent, failure.Total, failure.Elapsed = u.arrived.Load(), u.total, time.Since(u.began)
	failure.Compressed = u.compressed
	if failure.Kind == FailStalled && failure.Limit == 0 {
		failure.Limit = u.o.receiveTimeout()
	}
	if failure.Kind == FailIntegrity && u.compressed {
		// A consistent but wrong compressed form is made again at the next start.
		removeKeptGzip(u.o.ArtifactDir, u.c.Artifact.SHA256)
	}
	if u.c.wd.frozen.Load() && (failure.Kind == FailStalled || failure.Kind == FailConnectionLost) {
		failure.Kind = FailSuspended
	}
}

// removeKeptGzip forgets the kept compressed form of the artifact with this SHA-256.
func removeKeptGzip(directory, digest string) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return
	}
	defer root.Close()
	name := gzipCacheName + digest
	_ = root.Remove(name + ".sum")
	_ = root.Remove(name)
}

// writeAtomic writes name through a private temporary name and a rename, and
// says whether it did.
func writeAtomic(root *os.Root, name string, data []byte) bool {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return false
	}
	temp := gzipCacheName + "tmp-" + hex.EncodeToString(suffix[:])
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, privateFileMode)
	if err != nil {
		return false
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = root.Rename(temp, name)
	}
	if err != nil {
		_ = root.Remove(temp)
	}
	return err == nil
}

// parseUpload reads the node's upload request. A bare "SB1 UPLOAD <token>" asks
// for the raw artifact and reports no progress (the Windows script); the full
// form is "SB1 UPLOAD <token> raw|gzip <bytes>". ok is false for anything else.
func parseUpload(line, token string) (bool, int64, bool, bool) {
	if line == "SB1 UPLOAD "+token {
		return false, -1, false, true
	}
	rest, found := strings.CutPrefix(line, "SB1 UPLOAD "+token+" ")
	if !found {
		return false, 0, false, false
	}
	encoding, count, cut := strings.Cut(rest, " ")
	if !cut || len(count) == 0 || len(count) > 12 {
		return false, 0, false, false
	}
	for _, r := range count {
		if r < '0' || r > '9' {
			return false, 0, false, false
		}
	}
	wire, err := strconv.ParseInt(count, 10, 64)
	if err != nil || encoding != "raw" && encoding != "gzip" {
		return false, 0, false, false
	}
	return encoding == "gzip", wire, true, true
}

// parseProgress reads "SB1 PROGRESS <token> <bytes>".
func parseProgress(line, token string) (int64, bool) {
	rest, found := strings.CutPrefix(line, "SB1 PROGRESS "+token+" ")
	if !found || len(rest) == 0 || len(rest) > 12 {
		return 0, false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	sent, err := strconv.ParseInt(rest, 10, 64)
	return sent, err == nil
}

var errUnexpectedStatus = errors.New("unexpected bootstrap status")
