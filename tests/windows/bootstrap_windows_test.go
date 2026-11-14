//go:build windows && windows_live

package windowslive_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/crypto/ssh"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func TestWindowsRemoteBootstrap(t *testing.T) {
	t.Parallel()
	harness := loadConfiguration(t)
	if harness.Address == "" || harness.User == "" || harness.ExpectedSID == "" || harness.DeployDir == "" {
		t.Fatal("real Windows OpenSSH setup is required; unavailable setup is not a passing or skipped proof")
	}
	cfg := isolatedConfiguration(t, harness)
	tests := []struct {
		name   string
		assert func(context.Context, *testing.T, *ssh.Client, *configuration, *bootstrap.Options)
	}{
		{"wrong_host_key_is_rejected", assertWrongHostKeyRejected},
		{"wrong_artifact_hash_is_rejected", assertWrongArtifactHashRejected},
		{"corrupted_real_upload_is_rejected", assertCorruptedUploadRejected},
		{"real_upload_launch_native_and_exe_cleanup", assertRemoteBootstrap},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			scoped := isolatedConfiguration(t, harness)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			t.Cleanup(cancel)
			options := remoteOptions(t, scoped)
			observer := dialSSH(ctx, t, scoped.Address, options.SSHConfig)
			test.assert(ctx, t, observer, scoped, options)
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	options := remoteOptions(t, cfg)
	observer := dialSSH(ctx, t, cfg.Address, options.SSHConfig)
	recordNativeStdioDiagnostic(ctx, t, observer, cfg)
}

func assertWrongHostKeyRejected(
	ctx context.Context,
	t *testing.T,
	observer *ssh.Client,
	cfg *configuration,
	options *bootstrap.Options,
) {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	bad := *options
	config := *options.SSHConfig
	config.HostKeyCallback = ssh.FixedHostKey(wrong)
	bad.SSHConfig = &config
	started := time.Now()
	broker, err := client.Remote(ctx, &bad)
	t.Logf("host-key rejection elapsed: %s", time.Since(started))
	if broker != nil {
		_ = broker.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "host key mismatch") {
		t.Fatalf("wrong host key did not fail host authentication: %v", err)
	}
	assertNoSessions(ctx, t, observer, cfg)
}

func assertWrongArtifactHashRejected(
	ctx context.Context,
	t *testing.T,
	observer *ssh.Client,
	cfg *configuration,
	options *bootstrap.Options,
) {
	t.Helper()
	bad := *options
	bad.Manifest.Artifacts = append([]bootstrap.Artifact(nil), options.Manifest.Artifacts...)
	bad.Manifest.Artifacts[0].SHA256 = strings.Repeat("0", 64)
	broker, err := client.Remote(ctx, &bad)
	if broker != nil {
		_ = broker.Close()
	}
	integrity, ok := errors.AsType[*bootstrap.Error](err)
	if !ok || integrity.Stage != "local integrity" || !strings.Contains(err.Error(), "SHA256 mismatch") {
		t.Fatalf("wrong artifact hash did not fail local integrity before upload: %v", err)
	}
	assertNoSessions(ctx, t, observer, cfg)
}

func assertRemoteBootstrap(
	ctx context.Context,
	t *testing.T,
	observer *ssh.Client,
	cfg *configuration,
	options *bootstrap.Options,
) {
	t.Helper()
	broker, err := client.Remote(ctx, options)
	if err != nil {
		t.Fatalf("real Windows SSH bootstrap: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := broker.Close(); closeErr != nil {
			t.Errorf("remote broker cleanup: %v", closeErr)
		}
	})
	session := inspectUploadedBroker(ctx, t, observer, cfg, options)
	process := call(
		ctx,
		t,
		broker,
		&v1.Request{Probe: "processes", Filter: &v1.Filter{Pid: session.Child}, Fields: []string{"executable"}},
	)
	if len(process.GetRecords()) != 1 || process.GetRecords()[0].GetProcess() == nil {
		t.Fatal("uploaded broker did not appear in its real native process snapshot")
	}
	uploaded := process.GetRecords()[0].GetProcess()
	if uploaded.GetRef() == nil || uploaded.GetRef().GetStartToken() == 0 || uploaded.GetUserId() != cfg.ExpectedSID ||
		uploaded.Executable == nil ||
		!strings.EqualFold(filepath.Clean(uploaded.GetExecutable()), filepath.Join(session.Directory, "broker.exe")) {
		t.Fatal("bootstrap launched the wrong executable, user, or native process lifetime")
	}
	runNativeConformance(ctx, t, broker, cfg, func() *workload {
		return remoteWorkload(ctx, t, cfg, options.SSHConfig)
	})
	assertLocalAccountSID(ctx, t, broker, cfg)
	if closeErr := broker.Close(); closeErr != nil {
		t.Fatalf("normal Windows remote Close: %v", closeErr)
	}
	assertNormalRemoteCleanup(ctx, t, observer, cfg, uploaded.GetRef())
}

func remoteOptions(t *testing.T, cfg *configuration) *bootstrap.Options {
	t.Helper()
	data, err := os.ReadFile(cfg.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := bootstrap.ParseManifest(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Artifacts) != 1 || manifest.Artifacts[0].Platform != "windows" ||
		manifest.Artifacts[0].Arch != runtime.GOARCH {
		t.Fatalf("native proof requires the actual Windows %s broker artifact", runtime.GOARCH)
	}
	key, err := os.ReadFile(cfg.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	key, err = os.ReadFile(cfg.HostPublicKey)
	if err != nil {
		t.Fatal(err)
	}
	host, _, _, _, err := ssh.ParseAuthorizedKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return &bootstrap.Options{
		Address: cfg.Address,
		SSHConfig: &ssh.ClientConfig{
			User: cfg.User, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
			HostKeyCallback: ssh.FixedHostKey(host), Timeout: 15 * time.Second,
		},
		Manifest: manifest, ArtifactDir: cfg.ArtifactDir, OwnerID: cfg.Owner,
		RemoteDirs: []string{cfg.DeployDir}, BootstrapTimeout: 60 * time.Second,
		CleanupTimeout: 20 * time.Second, MaxSessionDuration: 2 * time.Minute,
	}
}

func dialSSH(ctx context.Context, t *testing.T, address string, config *ssh.ClientConfig) *ssh.Client {
	t.Helper()
	dialCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	stop := context.AfterFunc(dialCtx, func() { _ = raw.Close() })
	defer stop()
	connection, channels, requests, err := ssh.NewClientConn(raw, address, config)
	if err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	connectionClient := ssh.NewClient(connection, channels, requests)
	t.Cleanup(func() { _ = connectionClient.Close() })
	return connectionClient
}

func recordNativeStdioDiagnostic(ctx context.Context, t *testing.T, connection *ssh.Client, cfg *configuration) {
	t.Helper()
	commandCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	session, err := connection.NewSession()
	if err != nil {
		t.Logf("native binary stdio diagnostic (not a conformance result): session: %v", err)
		return
	}
	defer session.Close()
	stop := context.AfterFunc(commandCtx, func() { _ = session.Close() })
	defer stop()
	var input [256]byte
	for index := range input {
		input[index] = byte(index)
	}
	var stdout, stderr cappedOutput
	session.Stdin = bytes.NewReader(input[:])
	session.Stdout, session.Stderr = &stdout, &stderr
	err = session.Run(nativeFixtureCommand(cfg.NativeFixture))
	t.Logf(
		"native binary stdio diagnostic (not a conformance result): equal=%t; err=%v; context=%v; sent=%d; received=%d; stdout=%x; stderr=%q",
		err == nil && !stdout.truncated && bytes.Equal(stdout.Bytes(), input[:]),
		err,
		commandCtx.Err(),
		len(input),
		stdout.Len(),
		stdout.Bytes(),
		stderr.String(),
	)
}

func nativeFixtureCommand(executable string, arguments ...string) string {
	size := len(executable) + len(`cmd.exe /d /s /c ""`) + 2
	for _, argument := range arguments {
		size += 1 + len(argument)
	}
	var command strings.Builder
	command.Grow(size)
	command.WriteString(`cmd.exe /d /s /c ""`)
	command.WriteString(executable)
	command.WriteByte('"')
	for _, argument := range arguments {
		command.WriteByte(' ')
		command.WriteString(argument)
	}
	command.WriteByte('"')
	return command.String()
}

func powershellCommand(script string) string {
	units := utf16.Encode([]rune("$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue';" + script))
	data := make([]byte, 2*len(units))
	for index, unit := range units {
		data[2*index], data[2*index+1] = byte(unit), byte(unit>>8)
	}
	return "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(
		data,
	)
}

type cappedOutput struct {
	bytes.Buffer

	truncated bool
}

func (output *cappedOutput) Write(data []byte) (int, error) {
	const maximum = 64 << 10
	count := len(data)
	if len(data) > maximum-output.Len() {
		data = data[:maximum-output.Len()]
		output.truncated = true
	}
	_, _ = output.Buffer.Write(data)
	return count, nil
}

func runFixtureCommand(ctx context.Context, connection *ssh.Client, command string) ([]byte, error) {
	commandCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	started := time.Now()
	stopOpening := context.AfterFunc(commandCtx, func() { _ = connection.Close() })
	session, err := connection.NewSession()
	openElapsed := time.Since(started)
	stopOpening()
	if err != nil {
		return nil, fmt.Errorf(
			"native fixture session open after %s: %w",
			openElapsed,
			errors.Join(err, commandCtx.Err()),
		)
	}
	defer session.Close()
	stop := context.AfterFunc(commandCtx, func() { _ = session.Close() })
	defer stop()
	var stdout, stderr cappedOutput
	session.Stdout, session.Stderr = &stdout, &stderr
	err = errors.Join(session.Run(command), commandCtx.Err())
	if err != nil {
		return nil, fmt.Errorf(
			"native fixture command: %w; open=%s; total=%s; stdout=%q; stderr=%q",
			err,
			openElapsed,
			time.Since(started),
			stdout.String(),
			stderr.String(),
		)
	}
	if stdout.truncated || stderr.truncated {
		return nil, errors.New("native fixture command exceeded its output bound")
	}
	return stdout.Bytes(), nil
}

type uploadedSession struct {
	Directory string `json:"directory"`
	Child     uint32 `json:"child"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	OwnerSID  string `json:"owner_sid"`
	Private   bool   `json:"private"`
	Owner     string `json:"owner"`
	Magic     string `json:"magic"`
	Phase     string `json:"phase"`
}

func remoteSessions(ctx context.Context, observer *ssh.Client, cfg *configuration) ([]uploadedSession, error) {
	data, err := runFixtureCommand(ctx, observer, nativeFixtureCommand(cfg.NativeFixture, "inventory",
		base64.StdEncoding.EncodeToString([]byte(cfg.DeployDir)),
		base64.StdEncoding.EncodeToString([]byte(cfg.Owner))))
	if err != nil {
		return nil, err
	}
	var sessions []uploadedSession
	if decodeErr := json.Unmarshal(bytes.TrimSpace(data), &sessions); decodeErr != nil {
		return nil, fmt.Errorf("native session inventory JSON: %w", decodeErr)
	}
	return sessions, nil
}

func inspectUploadedBroker(
	ctx context.Context,
	t *testing.T,
	observer *ssh.Client,
	cfg *configuration,
	options *bootstrap.Options,
) uploadedSession {
	t.Helper()
	sessions, err := remoteSessions(ctx, observer, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("real upload created %d sessions, want exactly one", len(sessions))
	}
	session := sessions[0]
	artifact := options.Manifest.Artifacts[0]
	if session.Magic != "SB_SESSION_V1" || session.Owner != cfg.Owner || session.Phase != "running" ||
		session.Child == 0 {
		t.Fatal("real upload omitted its running, owner-scoped session marker")
	}
	if session.SHA256 != artifact.SHA256 || session.Size != artifact.Size {
		t.Fatal("remote uploaded .exe bytes disagreed with the trusted artifact manifest")
	}
	if !session.Private || session.OwnerSID != cfg.ExpectedSID {
		t.Fatal("remote deployment directory was not private to the nonadministrator test SID")
	}
	return session
}

func assertNoSessions(ctx context.Context, t *testing.T, observer *ssh.Client, cfg *configuration) {
	t.Helper()
	sessions, err := remoteSessions(ctx, observer, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Fatal("rejected SSH bootstrap left remote deployment artifacts")
	}
}

func assertNormalRemoteCleanup(
	ctx context.Context,
	t *testing.T,
	observer *ssh.Client,
	cfg *configuration,
	process *v1.ProcessRef,
) {
	t.Helper()
	await(ctx, t, "normal Windows .exe and session removal", func() (bool, error) {
		sessions, err := remoteSessions(ctx, observer, cfg)
		if err != nil || len(sessions) != 0 {
			return false, err
		}
		script := `$Live=$false
try{$P=[Diagnostics.Process]::GetProcessById(` + strconv.FormatUint(uint64(process.GetPid()), 10) + `);try{$Live=($P.StartTime.ToUniversalTime().ToFileTimeUtc() -eq ` + strconv.FormatUint(process.GetStartToken(), 10) + `)}finally{$P.Dispose()}}catch [ArgumentException]{}
[Console]::Out.WriteLine((ConvertTo-Json -InputObject @{live=$Live} -Compress))`
		data, err := runFixtureCommand(ctx, observer, powershellCommand(script))
		if err != nil {
			return false, err
		}
		var status struct {
			Live bool `json:"live"`
		}
		if decodeErr := json.Unmarshal(bytes.TrimSpace(data), &status); decodeErr != nil {
			return false, decodeErr
		}
		return !status.Live, nil
	})
}

func assertLocalAccountSID(ctx context.Context, t *testing.T, broker *client.Client, cfg *configuration) {
	t.Helper()
	batch := call(ctx, t, broker, &v1.Request{Probe: "identity.users", Limit: 4096})
	for _, record := range batch.GetRecords() {
		identity := record.GetIdentity()
		if identity != nil && identity.GetUserId() == cfg.ExpectedSID {
			if !strings.EqualFold(identity.GetName(), cfg.User) ||
				!strings.HasPrefix(identity.GetSource(), "windows:") {
				t.Fatal("local NetAPI account enumeration disagreed with the temporary user's SID")
			}
			return
		}
	}
	t.Fatal("native local account enumeration omitted the actual SSH test SID")
}

func remoteWorkload(ctx context.Context, t *testing.T, cfg *configuration, config *ssh.ClientConfig) *workload {
	t.Helper()
	connection := dialSSH(ctx, t, cfg.Address, config)
	session, err := connection.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	session.Stderr = os.Stderr
	marker := cfg.Owner + "-remote"
	if startErr := session.Start(nativeFixtureCommand(cfg.Workload, "-marker", marker)); startErr != nil {
		_ = session.Close()
		t.Fatal(startErr)
	}
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	work := &workload{stop: func() error {
		closeErr := stdin.Close()
		select {
		case waitErr := <-done:
			return errors.Join(closeErr, waitErr)
		case <-time.After(15 * time.Second):
			_ = session.Close()
			_ = connection.Close()
			return errors.New("real SSH workload failed to exit after stdin cleanup")
		}
	}}
	t.Cleanup(func() {
		if closeErr := work.close(); closeErr != nil {
			t.Errorf("remote native fixture cleanup: %v", closeErr)
		}
	})
	work.info = decodeWorkload(ctx, t, stdout, marker)
	if work.info.SID != cfg.ExpectedSID {
		t.Fatal("SSH fixture did not run as the temporary nonadministrator SID")
	}
	return work
}
