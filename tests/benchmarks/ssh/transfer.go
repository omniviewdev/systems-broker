package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

type discardCounter struct {
	count atomic.Int64
}

func (d *discardCounter) Write(data []byte) (int, error) {
	d.count.Add(int64(len(data)))
	return len(data), nil
}

func transfer(ctx context.Context, input *inputs, result *uploadResult) error {
	result.Stage = "tcp_and_authenticated_ssh"
	started := time.Now()
	dialer := &net.Dialer{Timeout: sshTimeout}
	transport, err := dialer.DialContext(ctx, "tcp", input.address)
	if err != nil {
		return err
	}
	defer transport.Close()
	stop := context.AfterFunc(ctx, func() { _ = transport.Close() })
	defer stop()
	deadline, ok := ctx.Deadline()
	if !ok {
		return errors.New("upload requires a bounded context")
	}
	client, err := authenticateSSH(transport, deadline, input)
	if err != nil {
		return err
	}
	defer client.Close()
	result.Timings["tcp_and_authenticated_ssh"] = time.Since(started).Nanoseconds()
	result.SSHServerVersion = string(client.ServerVersion())
	return transferArtifact(client, input, result)
}

func authenticateSSH(transport net.Conn, deadline time.Time, input *inputs) (*ssh.Client, error) {
	handshakeDeadline := time.Now().Add(sshTimeout)
	if deadline.Before(handshakeDeadline) {
		handshakeDeadline = deadline
	}
	if err := transport.SetDeadline(handshakeDeadline); err != nil {
		return nil, err
	}
	connection, channels, requests, err := ssh.NewClientConn(transport, input.address, input.config)
	if err != nil {
		return nil, err
	}
	client := ssh.NewClient(connection, channels, requests)
	if err = transport.SetDeadline(deadline); err != nil {
		_ = client.Close()
		return nil, err
	}
	return client, nil
}

func transferArtifact(client *ssh.Client, input *inputs, result *uploadResult) error {
	result.Stage = "remote_private_destination_ready"
	started := time.Now()
	session, err := client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	stderr := &discardCounter{}
	session.Stderr = stderr
	defer func() { result.RemoteStderrBytes = stderr.count.Load() }()
	stdin, err := session.StdinPipe()
	if err != nil {
		return err
	}
	defer stdin.Close()
	reader, err := prepareDestination(session, input)
	if err != nil {
		return err
	}
	result.Timings["ssh_session_and_remote_private_destination_ready"] = time.Since(started).Nanoseconds()
	return copyAndVerify(input, result, session, stdin, reader)
}

func prepareDestination(session *ssh.Session, input *inputs) (*bufio.Reader, error) {
	stdout, err := session.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = session.Start(remoteCommand(input.artifact.Size, input.artifact.SHA256)); err != nil {
		return nil, err
	}
	reader := bufio.NewReaderSize(stdout, maxStatusBytes)
	line, err := statusLine(reader)
	if err != nil {
		return nil, err
	}
	if line != "READY" {
		return nil, errors.New("unexpected private destination readiness status")
	}
	return reader, nil
}

func copyAndVerify(
	input *inputs,
	result *uploadResult,
	session *ssh.Session,
	stdin io.WriteCloser,
	reader *bufio.Reader,
) error {
	result.Stage = "isolated_artifact_copy"
	copyStarted := time.Now()
	copied, err := io.CopyN(stdin, input.file, input.artifact.Size)
	copyFinished := time.Now()
	result.Timings["isolated_io_copy_n"] = copyFinished.Sub(copyStarted).Nanoseconds()
	result.BytesCopied = copied
	if err != nil {
		return err
	}
	result.Stage = "remote_integrity_cleanup_and_exit"
	if err = stdin.Close(); err != nil {
		return err
	}
	line, err := statusLine(reader)
	if err != nil {
		return err
	}
	if line != fmt.Sprintf("VERIFIED %s %d", input.artifact.SHA256, input.artifact.Size) {
		return errors.New("remote size/SHA-256 verification or cleanup was not confirmed")
	}
	if _, err = reader.ReadByte(); !errors.Is(err, io.EOF) {
		return errors.New("expected bounded status output followed by EOF")
	}
	if err = session.Wait(); err != nil {
		return err
	}
	finished := time.Now()
	result.Timings["remote_integrity_cleanup_ack_and_exit_after_copy"] = finished.Sub(copyFinished).Nanoseconds()
	result.Timings["copy_to_remote_verified_cleanup_and_exit"] = finished.Sub(copyStarted).Nanoseconds()
	result.VerifiedCleanupAndExit = true
	result.Stage = "complete"
	return nil
}

func statusLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return "", errors.New("missing, oversized, or incomplete remote upload status")
	}
	return string(line[:len(line)-1]), nil
}

// Only size and the SHA-256 from ParseManifest enter this fixed fixture command.
// The remote trap owns one mktemp directory; it never touches another session.
func remoteCommand(size int64, sha256 string) string {
	script := fmt.Sprintf(`set -eu
umask 077
dir=
cleanup() {
    status=$?
    trap - EXIT HUP INT TERM
    if [ -n "$dir" ]; then
        rm -f -- "$dir/broker" || status=1
        rmdir -- "$dir" || status=1
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
dir=$(mktemp -d /tmp/systems-broker-upload.XXXXXXXX)
printf 'READY\n'
head -c %d > "$dir/broker"
test "$(wc -c < "$dir/broker")" -eq %d
actual=$(sha256sum "$dir/broker")
test "${actual%%%% *}" = '%s'
chmod 0700 "$dir/broker"
rm -f -- "$dir/broker"
rmdir -- "$dir"
dir=
printf 'VERIFIED %s %d\n'
`, size, size, sha256, sha256, size)
	return "sh -c '" + strings.ReplaceAll(script, "'", "'\"'\"'") + "'"
}
