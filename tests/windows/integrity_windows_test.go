//go:build windows && windows_live

package windowslive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// integrityFaultConn forwards real SSH ciphertext unchanged. Before the first
// artifact packet, it changes an unread source byte after local verification.
// The actual Windows server must reject the resulting SHA-256 mismatch.
// Small SSH packets do not trigger the probe; script-upload packets cannot
// trigger mutation until the real private deployment directory exists.
type integrityFaultConn struct {
	net.Conn
	mu       sync.Mutex
	prepared func() (bool, error)
	inject   func() error
	injected bool
}

func (connection *integrityFaultConn) Write(data []byte) (int, error) {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if !connection.injected && len(data) >= 16<<10 {
		prepared, err := connection.prepared()
		if err != nil {
			return 0, err
		}
		if prepared {
			if err := connection.inject(); err != nil {
				return 0, err
			}
			connection.injected = true
		}
	}
	return connection.Conn.Write(data)
}

func (connection *integrityFaultConn) didInject() bool {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	return connection.injected
}

func assertCorruptedUploadRejected(
	t *testing.T,
	ctx context.Context,
	observer *ssh.Client,
	cfg configuration,
	options bootstrap.Options,
) {
	t.Helper()
	artifact := options.Manifest.Artifacts[0]
	if artifact.Size <= 64<<10 {
		t.Fatal("real broker must exceed the streaming buffer for the unread-source integrity fault")
	}
	directory := t.TempDir()
	path := filepath.Join(directory, artifact.Name)
	copyActualArtifact(t, filepath.Join(options.ArtifactDir, artifact.Name), path)
	badConfig := cfg
	badConfig.Owner += "_hash"
	bad := options
	bad.OwnerID = badConfig.Owner
	bad.ArtifactDir = directory
	var transport *integrityFaultConn
	bad.DialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
		raw, err := (&net.Dialer{}).DialContext(dialCtx, network, address)
		if err != nil {
			return nil, err
		}
		transport = &integrityFaultConn{
			Conn: raw,
			prepared: func() (bool, error) {
				return remoteDirectoryPrepared(ctx, observer, badConfig)
			},
			inject: func() error { return corruptUnreadByte(path, artifact.Size-1) },
		}
		return transport, nil
	}
	broker, err := client.Remote(ctx, &bad)
	if broker != nil {
		_ = broker.Close()
	}
	if transport == nil || !transport.didInject() {
		t.Fatalf("integrity fault did not reach a real staged Windows upload: %v", err)
	}
	var integrity *bootstrap.Error
	if !errors.As(err, &integrity) || integrity.Stage != "remote integrity" ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) {
		t.Fatalf("corrupted real upload did not fail remote integrity before launch: %v", err)
	}
	assertNoSessions(t, ctx, observer, badConfig)
}

func copyActualArtifact(t *testing.T, source, destination string) {
	t.Helper()
	input, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(output, input)
	if err := errors.Join(copyErr, output.Close()); err != nil {
		t.Fatal(err)
	}
}

func corruptUnreadByte(path string, offset int64) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("opening real artifact for the integrity fault: %w", err)
	}
	defer file.Close()
	var tail [1]byte
	if _, err := file.ReadAt(tail[:], offset); err != nil {
		return err
	}
	tail[0] ^= 0xff
	if _, err := file.WriteAt(tail[:], offset); err != nil {
		return err
	}
	return file.Sync()
}

func remoteDirectoryPrepared(ctx context.Context, observer *ssh.Client, cfg configuration) (bool, error) {
	script := `$Count=@(Get-ChildItem -LiteralPath ` + powershellQuote(
		cfg.DeployDir,
	) + ` -Directory -Force -Filter ` + powershellQuote(
		".systems-broker-"+cfg.Owner+"-*",
	) + `).Count
[Console]::Out.WriteLine((ConvertTo-Json -InputObject @{prepared=($Count -gt 0)} -Compress))`
	data, err := runPowerShell(ctx, observer, script)
	if err != nil {
		return false, err
	}
	var status struct {
		Prepared bool `json:"prepared"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(data), &status); err != nil {
		return false, err
	}
	return status.Prepared, nil
}
