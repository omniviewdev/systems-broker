package homebrewexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"slices"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	nativeOutputChunkBytes = 16 << 10
	nativeOutputBuffers    = 4
	nativeOutputQuota      = 1 << 20
	nativeOutputSinkWait   = 100 * time.Millisecond
	nativeOutputStreams    = 2
)

type nativeOutputChunk struct {
	data   [nativeOutputChunkBytes]byte
	length int
}

type nativeOutputStream struct {
	writer        io.Writer
	free          chan *nativeOutputChunk
	pending       chan *nativeOutputChunk
	done          chan struct{}
	delivered     atomic.Uint64
	sinkDiscarded atomic.Uint64
	failed        atomic.Bool
	count         uint64
	forwarded     uint64
	discarded     uint64
	complete      bool
}

type nativeOutputDrain struct {
	stream *nativeOutputStream
	err    error
}

// Upgrade belongs exclusively to a typed, detached one-operation owner worker.
// It has no client context, timeout kill, automatic retry or verification claim.
// The worker must persist its outcome and exit after this call. A blocked output
// sink can retain at most one bounded goroutine per stream until worker exit.
func (engine *Engine) Upgrade(selection *Selection, output Output) (ExecutionResult, error) {
	result := ExecutionResult{ExitCode: -1, OutputComplete: true}
	if engine == nil || !engine.config.AllowQueries || !engine.config.AllowFormulaUpgrades {
		return result, errors.New("native Homebrew formula upgrades are not enabled")
	}
	if !engine.identity.ControlsReviewed {
		return result, errors.New("native Homebrew execution requires a reviewed command profile")
	}
	if !engine.identity.Git.Known {
		return result, errNativeGitUnvalidated
	}
	selected, err := copyNativeSelection(selection)
	if err != nil {
		return result, err
	}
	if selected.Identity != engine.identity {
		return result, errors.New("native selection belongs to another enrolled identity")
	}
	if err = engine.takeNativeGateWithoutContext(); err != nil {
		return result, err
	}
	defer engine.releaseNativeGate()
	entry, err := engine.revalidateNativeSelection(&selected)
	if err != nil {
		return result, err
	}
	return engine.executeNativeUpgrade(entry.FullName, output)
}

func copyNativeSelection(selection *Selection) (Selection, error) {
	if selection == nil || selection.Kind != nativeFormulaKind || !validNativeComponent(selection.Name) ||
		!validNativeCanonical(
			selection.FullName,
		) || !validNativeText(selection.CurrentVersion, maxNativeVersionBytes) ||
		len(selection.DefinitionDigest) != nativeDigestHexBytes || len(selection.InstalledVersions) == 0 ||
		len(selection.InstalledVersions) > maxNativeKegs {
		return Selection{}, errors.New("native upgrade requires one exact canonical formula selection")
	}
	for _, char := range selection.DefinitionDigest {
		digit := char >= '0' && char <= '9'
		hexLetter := char >= 'a' && char <= 'f'
		if !digit && !hexLetter {
			return Selection{}, errors.New("native selection definition digest is malformed")
		}
	}
	if err := validateNativeStrings(selection.InstalledVersions, maxNativeKegs); err != nil {
		return Selection{}, err
	}
	selected := *selection
	selected.InstalledVersions = slices.Clone(selection.InstalledVersions)
	return selected, nil
}

func (engine *Engine) revalidateNativeSelection(selection *Selection) (Entry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), nativeQueryTimeout)
	defer cancel()
	snapshot, err := engine.queryNativeLocked(ctx)
	if err != nil {
		return Entry{}, fmt.Errorf("refresh exact native selection before submission: %w", err)
	}
	entry, err := matchNativeSelection(snapshot, selection)
	if err != nil {
		return Entry{}, err
	}
	if _, err = engine.Revalidate(ctx); err != nil {
		return Entry{}, fmt.Errorf("revalidate final native submission identity: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return Entry{}, fmt.Errorf("complete native submission preflight: %w", err)
	}
	return entry, nil
}

func matchNativeSelection(snapshot *Snapshot, selection *Selection) (Entry, error) {
	if snapshot == nil || snapshot.Identity != selection.Identity {
		return Entry{}, errors.New("native selection identity changed before submission")
	}
	for index := range snapshot.Entries {
		entry := &snapshot.Entries[index]
		if entry.Kind != selection.Kind || entry.FullName != selection.FullName {
			continue
		}
		if entry.Name != selection.Name || !entry.UpgradeEligible || entry.Pinned || !entry.PinnedKnown ||
			entry.Head || !entry.HeadKnown || !entry.Outdated || entry.CurrentVersion != selection.CurrentVersion ||
			entry.DefinitionDigest != selection.DefinitionDigest ||
			!slices.Equal(entry.InstalledVersions, selection.InstalledVersions) {
			return Entry{}, errors.New("native selected formula changed or is no longer eligible")
		}
		return *entry, nil
	}
	return Entry{}, errors.New("native selected canonical formula is no longer installed")
}

func (engine *Engine) executeNativeUpgrade(token string, output Output) (ExecutionResult, error) {
	result := ExecutionResult{ExitCode: -1, OutputComplete: true}
	if !validNativeCanonical(token) {
		return result, errors.New("native upgrade target is not a canonical formula token")
	}
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		return result, fmt.Errorf("create native stdout pipe: %w", err)
	}
	stderrRead, stderrWrite, err := os.Pipe()
	if err != nil {
		return result, errors.Join(fmt.Errorf("create native stderr pipe: %w", err),
			stdoutRead.Close(), stdoutWrite.Close())
	}
	// Enrollment binds an absolute executable; native writes never perform PATH lookup.
	executable := nativeExecutable(&engine.config)
	command := &exec.Cmd{
		Path:   executable,
		Args:   []string{executable, "upgrade", "--formula", "--no-ask", token},
		Env:    nativeEnvironment(&engine.config),
		Dir:    engine.config.Home,
		Stdout: stdoutWrite,
		Stderr: stderrWrite,
	}
	if err = command.Start(); err != nil {
		return result, errors.Join(fmt.Errorf("start native formula upgrade: %w", err),
			stdoutRead.Close(), stdoutWrite.Close(), stderrRead.Close(), stderrWrite.Close())
	}
	result.Started = true
	pipeErr := errors.Join(stdoutWrite.Close(), stderrWrite.Close())
	stdout := newNativeOutputStream(output.Stdout)
	stderr := newNativeOutputStream(output.Stderr)
	drained := make(chan nativeOutputDrain, nativeOutputStreams)
	go drainNativeOutput(stdoutRead, stdout, drained)
	go drainNativeOutput(stderrRead, stderr, drained)
	var startedErr error
	if output.OnStarted != nil {
		startedErr = output.OnStarted(command.Process.Pid)
		if startedErr != nil {
			startedErr = fmt.Errorf("record started native formula upgrade: %w", startedErr)
		}
	}
	waitErr := command.Wait()
	setNativeCompletion(&result, command.ProcessState)
	first, second := <-drained, <-drained
	result.StdoutBytes, result.StderrBytes = stdout.count, stderr.count
	result.OutputBytes = addNativeOutputCounts(stdout.count, stderr.count)
	result.StreamsDrained = result.Exited && first.err == nil && second.err == nil && pipeErr == nil
	result.OutputComplete = finishNativeOutput(stdout, stderr) && result.StreamsDrained &&
		stdout.count <= math.MaxUint64-stderr.count
	result.DiscardedBytes = addNativeOutputCounts(
		addNativeOutputCounts(stdout.discarded, stderr.discarded),
		addNativeOutputCounts(stdout.sinkDiscarded.Load(), stderr.sinkDiscarded.Load()))
	return result, errors.Join(startedErr, nativeUpgradeWaitError(waitErr), pipeErr, first.err, second.err)
}

func setNativeCompletion(result *ExecutionResult, state *os.ProcessState) {
	if state == nil {
		return
	}
	result.Exited, result.ExitCode = true, state.ExitCode()
	status, valid := state.Sys().(syscall.WaitStatus)
	if valid && status.Signaled() {
		result.Signal = status.Signal().String()
	}
}

func nativeUpgradeWaitError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("native formula upgrade completion: %w", err)
}

func newNativeOutputStream(writer io.Writer) *nativeOutputStream {
	stream := &nativeOutputStream{writer: writer, complete: true}
	if writer == nil {
		return stream
	}
	stream.free = make(chan *nativeOutputChunk, nativeOutputBuffers)
	stream.pending = make(chan *nativeOutputChunk, nativeOutputBuffers)
	stream.done = make(chan struct{})
	buffers := make([]nativeOutputChunk, nativeOutputBuffers)
	for index := range buffers {
		stream.free <- &buffers[index]
	}
	go stream.deliver()
	return stream
}

func (stream *nativeOutputStream) deliver() {
	defer close(stream.done)
	for chunk := range stream.pending {
		count := 0
		if !stream.failed.Load() {
			var err error
			count, err = stream.writer.Write(chunk.data[:chunk.length])
			if count < 0 || count > chunk.length {
				count = 0
			}
			stream.delivered.Add(uint64(count))
			if err != nil || count != chunk.length {
				stream.failed.Store(true)
			}
		}
		discarded := chunk.length - count
		if discarded > 0 {
			stream.sinkDiscarded.Add(uint64(discarded))
		}
		stream.free <- chunk
	}
}

func drainNativeOutput(reader *os.File, stream *nativeOutputStream, drained chan<- nativeOutputDrain) {
	var buffer [nativeOutputChunkBytes]byte
	var readErr error
	for {
		count, err := reader.Read(buffer[:])
		if count != 0 {
			stream.accept(buffer[:count])
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = fmt.Errorf("drain native diagnostic output: %w", err)
			}
			break
		}
	}
	if stream.pending != nil {
		close(stream.pending)
	}
	drained <- nativeOutputDrain{stream: stream, err: errors.Join(readErr, reader.Close())}
}

func (stream *nativeOutputStream) accept(data []byte) {
	count := uint64(len(data))
	if count > math.MaxUint64-stream.count {
		stream.complete = false
	}
	stream.count = addNativeOutputCounts(stream.count, count)
	if stream.writer == nil || stream.failed.Load() || stream.forwarded >= nativeOutputQuota {
		stream.complete = false
		stream.discarded = addNativeOutputCounts(stream.discarded, count)
		return
	}
	length := min(len(data), nativeOutputQuota-int(stream.forwarded))
	select {
	case chunk := <-stream.free:
		if length != len(data) {
			stream.complete = false
			stream.discarded = addNativeOutputCounts(stream.discarded, count-uint64(length))
		}
		copied := copy(chunk.data[:], data[:length])
		chunk.length = copied
		if copied > 0 {
			stream.forwarded += uint64(copied)
		}
		stream.pending <- chunk
	default:
		stream.complete = false
		stream.discarded = addNativeOutputCounts(stream.discarded, count)
	}
}

func finishNativeOutput(streams ...*nativeOutputStream) bool {
	timer := time.NewTimer(nativeOutputSinkWait)
	defer timer.Stop()
	complete := true
	for _, stream := range streams {
		if stream.writer == nil {
			if stream.count != 0 {
				complete = false
			}
			continue
		}
		select {
		case <-stream.done:
			if !stream.complete || stream.failed.Load() || stream.delivered.Load() != stream.count {
				complete = false
			}
		case <-timer.C:
			return false
		}
	}
	return complete
}

func addNativeOutputCounts(first, second uint64) uint64 {
	if second > math.MaxUint64-first {
		return math.MaxUint64
	}
	return first + second
}
