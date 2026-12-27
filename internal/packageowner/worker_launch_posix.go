//go:build darwin || linux

package packageowner

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const workerReadinessTimeout = 5 * time.Second

// launchWorker returns started=true once the worker fork/exec succeeds. A later
// failure is ambiguous, never evidence that native submission did not occur.
func (s *service) launchWorker(record *jobRecord, fence *prefixFence) (bool, error) {
	if record == nil || fence == nil || fence.file() == nil || record.WorkerNonce == "" {
		return false, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"typed worker requires durable intent, a private bootstrap secret, and an inherited prefix fence",
		)
	}
	executable, err := os.Executable()
	if err != nil {
		return false, ownerError(err, "locate current Broker executable")
	}
	bootstrapRead, bootstrapWrite, err := os.Pipe()
	if err != nil {
		return false, err
	}
	defer bootstrapRead.Close()
	// The bounded nonce fits in one empty private pipe before fork. No secret is
	// present in argv, environment, ordinary logs, or the public owner protocol.
	_, writeErr := bootstrapWrite.WriteString(record.WorkerNonce)
	closeErr := bootstrapWrite.Close()
	if err = errors.Join(writeErr, closeErr); err != nil {
		return false, err
	}
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		return false, err
	}
	defer readyRead.Close()
	defer readyWrite.Close()
	if err = readyRead.SetReadDeadline(time.Now().Add(workerReadinessTimeout)); err != nil {
		return false, err
	}
	command := typedWorkerCommand(
		executable,
		s.store.rootPath(),
		record.Receipt.GetRef().GetJobId(),
		bootstrapRead,
		fence.file(),
		readyWrite,
	)
	if err = command.Start(); err != nil {
		return false, err
	}
	// Never wait synchronously for a native operation, attach a client context,
	// or signal this detached worker when its listener goes away.
	go func() { _ = command.Wait() }()
	_ = bootstrapRead.Close()
	_ = readyWrite.Close()
	return true, readWorkerStartup(readyRead)
}

func readWorkerStartup(reader io.Reader) error {
	var message [workerStartupStatusBytes]byte
	if _, err := io.ReadFull(reader, message[:]); err != nil {
		return extension.Status(
			v1.Code_DATA_GAP,
			"typed worker startup status was not established after launch; native submission remains possible",
		)
	}
	status := workerStartupStatus{stage: workerStartupStage(message[2]), cause: workerStartupCause(message[3])}
	if message[0] != 'W' || message[1] != workerStartupProtocolVersion || !status.valid() {
		return extension.Status(
			v1.Code_DATA_GAP,
			"typed worker startup status was invalid after launch; native submission remains possible",
		)
	}
	if status.stage != workerStartupReady {
		return workerStartupError{status: status}
	}
	return nil
}

func typedWorkerCommand(executable, stateDir, jobID string, bootstrap, fence, readiness *os.File) *exec.Cmd {
	command := exec.CommandContext(
		context.Background(), executable, "package-owner", "worker", "--state-dir", stateDir, "--job", jobID,
	)
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C", "LC_ALL=C"}
	command.ExtraFiles = []*os.File{bootstrap, fence, readiness}
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Nil standard streams become /dev/null. Setsid drops the controlling TTY;
	// native bootstrap secrets, the fence and bounded startup status use only FD3/FD4/FD5.
	return command
}

func (status workerStartupStatus) bytes() [workerStartupStatusBytes]byte {
	return [workerStartupStatusBytes]byte{'W', workerStartupProtocolVersion, byte(status.stage), byte(status.cause)}
}
