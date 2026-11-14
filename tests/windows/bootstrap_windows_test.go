//go:build windows && windows_live

package windowslive

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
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
	cfg := loadConfiguration(t)
	if cfg.Address == "" || cfg.User == "" || cfg.ExpectedSID == "" || cfg.DeployDir == "" {
		t.Fatal("real Windows OpenSSH setup is required; unavailable setup is not a passing or skipped proof")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	options := remoteOptions(t, cfg)
	observer := dialSSH(t, ctx, cfg.Address, options.SSHConfig)
	t.Run("wrong_host_key_is_rejected", func(t *testing.T) {
		public, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		wrong, err := ssh.NewPublicKey(public)
		if err != nil {
			t.Fatal(err)
		}
		bad := options
		config := *options.SSHConfig
		config.HostKeyCallback = ssh.FixedHostKey(wrong)
		bad.SSHConfig = &config
		broker, err := client.Remote(ctx, &bad)
		if broker != nil {
			_ = broker.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "host key mismatch") {
			t.Fatalf("wrong host key did not fail host authentication: %v", err)
		}
		assertNoSessions(t, ctx, observer, cfg)
	})
	t.Run("wrong_artifact_hash_is_rejected", func(t *testing.T) {
		bad := options
		bad.Manifest.Artifacts = append([]bootstrap.Artifact(nil), options.Manifest.Artifacts...)
		bad.Manifest.Artifacts[0].SHA256 = strings.Repeat("0", 64)
		broker, err := client.Remote(ctx, &bad)
		if broker != nil {
			_ = broker.Close()
		}
		var integrity *bootstrap.Error
		if !errors.As(err, &integrity) || integrity.Stage != "local integrity" ||
			!strings.Contains(err.Error(), "SHA256 mismatch") {
			t.Fatalf("wrong artifact hash did not fail local integrity before upload: %v", err)
		}
		assertNoSessions(t, ctx, observer, cfg)
	})
	t.Run("corrupted_real_upload_is_rejected", func(t *testing.T) {
		assertCorruptedUploadRejected(t, ctx, observer, cfg, options)
	})
	t.Run("real_upload_launch_native_and_exe_cleanup", func(t *testing.T) {
		broker, err := client.Remote(ctx, &options)
		if err != nil {
			t.Fatalf("real Windows SSH bootstrap: %v", err)
		}
		t.Cleanup(func() {
			if err := broker.Close(); err != nil {
				t.Errorf("remote broker cleanup: %v", err)
			}
		})
		session := inspectUploadedBroker(t, ctx, observer, cfg, options)
		process := call(
			t,
			ctx,
			broker,
			&v1.Request{Probe: "processes", Filter: &v1.Filter{Pid: session.Child}, Fields: []string{"executable"}},
		)
		if len(process.Records) != 1 || process.Records[0].GetProcess() == nil {
			t.Fatal("uploaded broker did not appear in its real native process snapshot")
		}
		uploaded := process.Records[0].GetProcess()
		if uploaded.Ref == nil || uploaded.Ref.StartToken == 0 || uploaded.UserId != cfg.ExpectedSID ||
			uploaded.Executable == nil ||
			!strings.EqualFold(filepath.Clean(*uploaded.Executable), filepath.Join(session.Directory, "broker.exe")) {
			t.Fatal("bootstrap launched the wrong executable, user, or native process lifetime")
		}
		runNativeConformance(t, ctx, broker, cfg, func() *workload {
			return remoteWorkload(t, ctx, cfg, options.SSHConfig)
		})
		assertLocalAccountSID(t, ctx, broker, cfg)
		if err := broker.Close(); err != nil {
			t.Fatalf("normal Windows remote Close: %v", err)
		}
		assertNormalRemoteCleanup(t, ctx, observer, cfg, uploaded.Ref)
	})
	recordNativeStdioDiagnostic(t, ctx, observer, cfg)
}

func remoteOptions(t *testing.T, cfg configuration) bootstrap.Options {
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
	return bootstrap.Options{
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

func dialSSH(t *testing.T, ctx context.Context, address string, config *ssh.ClientConfig) *ssh.Client {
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

func recordNativeStdioDiagnostic(t *testing.T, ctx context.Context, connection *ssh.Client, cfg configuration) {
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
	err = session.Run(`cmd.exe /d /s /c ""` + cfg.StdioEcho + `""`)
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

func powershellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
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

func runPowerShell(ctx context.Context, connection *ssh.Client, script string) ([]byte, error) {
	commandCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	session, err := connection.NewSession()
	if err != nil {
		return nil, err
	}
	defer session.Close()
	stop := context.AfterFunc(commandCtx, func() { _ = session.Close() })
	defer stop()
	var stdout, stderr cappedOutput
	session.Stdout, session.Stderr = &stdout, &stderr
	if err := session.Run(powershellCommand(script)); err != nil {
		return nil, fmt.Errorf(
			"native PowerShell fixture: %w; context=%v; stdout=%q; stderr=%q",
			err,
			commandCtx.Err(),
			stdout.String(),
			stderr.String(),
		)
	}
	if stdout.truncated || stderr.truncated {
		return nil, errors.New("native PowerShell fixture exceeded its output bound")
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

func remoteSessions(ctx context.Context, observer *ssh.Client, cfg configuration) ([]uploadedSession, error) {
	script := `$SID=[Security.Principal.WindowsIdentity]::GetCurrent().User
$Sessions=@(Get-ChildItem -LiteralPath ` + powershellQuote(cfg.DeployDir) + ` -Directory -Force -Filter ` + powershellQuote(".systems-broker-"+cfg.Owner+"-*") + ` | ForEach-Object {
    $Mark=[IO.File]::ReadAllText((Join-Path $_.FullName '.owner')) | ConvertFrom-Json
    $ACL=Get-Acl -LiteralPath $_.FullName
    $Private=$ACL.AreAccessRulesProtected
    foreach($Rule in $ACL.GetAccessRules($true,$true,[Security.Principal.SecurityIdentifier])){if($Rule.IdentityReference.Value -ne $SID.Value){$Private=$false}}
    $Path=Join-Path $_.FullName 'broker.exe'
    $Hash='';$Length=0
    if(Test-Path -LiteralPath $Path){$Hash=(Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant();$Length=(Get-Item -LiteralPath $Path).Length}
    @{directory=$_.FullName;child=$Mark.Child;sha256=$Hash;size=$Length;owner_sid=$ACL.GetOwner([Security.Principal.SecurityIdentifier]).Value;private=$Private;owner=$Mark.Owner;magic=$Mark.Magic;phase=$Mark.Phase}
})
if($Sessions.Count -eq 0){[Console]::Out.WriteLine('[]')}else{[Console]::Out.WriteLine((ConvertTo-Json -InputObject $Sessions -Depth 4 -Compress))}`
	data, err := runPowerShell(ctx, observer, script)
	if err != nil {
		return nil, err
	}
	var sessions []uploadedSession
	if err := json.Unmarshal(bytes.TrimSpace(data), &sessions); err != nil {
		return nil, fmt.Errorf("native session inventory JSON: %w", err)
	}
	return sessions, nil
}

func inspectUploadedBroker(
	t *testing.T,
	ctx context.Context,
	observer *ssh.Client,
	cfg configuration,
	options bootstrap.Options,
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

func assertNoSessions(t *testing.T, ctx context.Context, observer *ssh.Client, cfg configuration) {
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
	t *testing.T,
	ctx context.Context,
	observer *ssh.Client,
	cfg configuration,
	process *v1.ProcessRef,
) {
	t.Helper()
	await(t, ctx, "normal Windows .exe and session removal", func() (bool, error) {
		sessions, err := remoteSessions(ctx, observer, cfg)
		if err != nil || len(sessions) != 0 {
			return false, err
		}
		script := `$Live=$false
try{$P=[Diagnostics.Process]::GetProcessById(` + fmt.Sprint(process.Pid) + `);try{$Live=($P.StartTime.ToUniversalTime().ToFileTimeUtc() -eq ` + fmt.Sprint(process.StartToken) + `)}finally{$P.Dispose()}}catch [ArgumentException]{}
[Console]::Out.WriteLine((ConvertTo-Json -InputObject @{live=$Live} -Compress))`
		data, err := runPowerShell(ctx, observer, script)
		if err != nil {
			return false, err
		}
		var status struct {
			Live bool `json:"live"`
		}
		if err := json.Unmarshal(bytes.TrimSpace(data), &status); err != nil {
			return false, err
		}
		return !status.Live, nil
	})
}

func assertLocalAccountSID(t *testing.T, ctx context.Context, broker *client.Client, cfg configuration) {
	t.Helper()
	batch := call(t, ctx, broker, &v1.Request{Probe: "identity.users", Limit: 4096})
	for _, record := range batch.Records {
		identity := record.GetIdentity()
		if identity != nil && identity.UserId == cfg.ExpectedSID {
			if !strings.EqualFold(identity.Name, cfg.User) || !strings.HasPrefix(identity.Source, "windows:") {
				t.Fatal("local NetAPI account enumeration disagreed with the temporary user's SID")
			}
			return
		}
	}
	t.Fatal("native local account enumeration omitted the actual SSH test SID")
}

func remoteWorkload(t *testing.T, ctx context.Context, cfg configuration, config *ssh.ClientConfig) *workload {
	t.Helper()
	connection := dialSSH(t, ctx, cfg.Address, config)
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
	if err := session.Start(powershellCommand(remoteWorkloadScript(cfg.Workload, marker))); err != nil {
		_ = session.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	work := &workload{stop: func() error {
		_, writeErr := io.WriteString(stdin, "stop\n")
		closeErr := stdin.Close()
		select {
		case err := <-done:
			return errors.Join(writeErr, closeErr, err)
		case <-time.After(15 * time.Second):
			_ = session.Close()
			_ = connection.Close()
			return errors.New("real SSH workload failed to exit after stdin cleanup")
		}
	}}
	t.Cleanup(func() {
		if err := work.close(); err != nil {
			t.Errorf("remote native fixture cleanup: %v", err)
		}
	})
	work.info = decodeWorkload(t, ctx, stdout, marker)
	if work.info.SID != cfg.ExpectedSID {
		t.Fatal("SSH fixture did not run as the temporary nonadministrator SID")
	}
	return work
}

func remoteWorkloadScript(path, marker string) string {
	return `$Info=New-Object Diagnostics.ProcessStartInfo
$Info.FileName=` + powershellQuote(path) + `
$Info.Arguments='-marker '+` + powershellQuote(marker) + `
$Info.UseShellExecute=$false;$Info.CreateNoWindow=$true
$Info.RedirectStandardInput=$true;$Info.RedirectStandardOutput=$true;$Info.RedirectStandardError=$true
$Child=New-Object Diagnostics.Process
$Child.StartInfo=$Info
$Started=$false
try{
    if(-not $Child.Start()){throw 'Native workload did not start'}
    $Started=$true
    $Errors=$Child.StandardError.BaseStream.CopyToAsync([Console]::OpenStandardError())
    $Ready=$Child.StandardOutput.ReadLine()
    if(-not $Ready){throw 'Native workload omitted readiness'}
    [Console]::Out.WriteLine($Ready);[Console]::Out.Flush()
    [void][Console]::In.ReadLine()
    $Child.StandardInput.WriteLine('stop');$Child.StandardInput.Close()
    if(-not $Child.WaitForExit(5000)){throw 'Native workload exit deadline'}
    if(-not $Errors.Wait(5000)){throw 'Native workload stderr deadline'}
    if($Child.ExitCode -ne 0){throw 'Native workload failed'}
}finally{
    if($Started -and -not $Child.HasExited){$Child.Kill();[void]$Child.WaitForExit(5000)}
    $Child.Dispose()
}`
}
