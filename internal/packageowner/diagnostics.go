package packageowner

import (
	"io"
	"math"
	"sync"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

const workerDiagnosticBytes = 64 << 10

// workerDiagnostics retains private bytes only for this one-operation process.
// It performs no filesystem or terminal I/O on a native output delivery goroutine.
// Receipt counters survive settlement; raw provider output never enters a response.
// Each stream has its own quota so output pressure cannot hide the other stream.
// Bytes are discarded after quota or sealing, never returned as sink errors.
type workerDiagnostics struct {
	mu          sync.Mutex
	stdout      [workerDiagnosticBytes / 2]byte
	stderr      [workerDiagnosticBytes / 2]byte
	stdoutBytes int
	stderrBytes int
	sealed      bool
	truncated   bool
}

type workerDiagnosticWriter struct {
	diagnostics *workerDiagnostics
	stderr      bool
}

func (diagnostics *workerDiagnostics) writers() (io.Writer, io.Writer) {
	return workerDiagnosticWriter{
		diagnostics: diagnostics,
	}, workerDiagnosticWriter{
		diagnostics: diagnostics,
		stderr:      true,
	}
}

func (writer workerDiagnosticWriter) Write(data []byte) (int, error) {
	diagnostics := writer.diagnostics
	diagnostics.mu.Lock()
	defer diagnostics.mu.Unlock()
	if diagnostics.sealed {
		return len(data), nil
	}
	retained, count := diagnostics.stdout[:], &diagnostics.stdoutBytes
	if writer.stderr {
		retained, count = diagnostics.stderr[:], &diagnostics.stderrBytes
	}
	accepted := copy(retained[*count:], data)
	*count += accepted
	diagnostics.truncated = diagnostics.truncated || accepted != len(data)
	return len(data), nil
}

func (diagnostics *workerDiagnostics) finish(result homebrewexec.ExecutionResult) *v1.PackageJobOutput {
	diagnostics.mu.Lock()
	defer diagnostics.mu.Unlock()
	diagnostics.sealed = true
	count := diagnostics.stdoutBytes + diagnostics.stderrBytes
	var retained uint64
	if count >= 0 && count <= workerDiagnosticBytes {
		retained = uint64(count)
	}
	total := workerOutputSum(result.StdoutBytes, result.StderrBytes)
	retained = min(retained, total)
	discarded := total - retained
	return &v1.PackageJobOutput{
		StdoutBytes: result.StdoutBytes, StderrBytes: result.StderrBytes,
		RetainedBytes: retained, DiscardedBytes: discarded,
		Truncated: diagnostics.truncated || discarded != 0 || !result.OutputComplete,
		Complete:  !result.Started || result.StreamsDrained,
	}
}

func workerOutputSum(first, second uint64) uint64 {
	if first > math.MaxUint64-second {
		return math.MaxUint64
	}
	return first + second
}
