//nolint:testpackage // Native Windows fixtures exercise the generated loader through inherited overlapped handles.
package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const windowsRelayBytes = 6<<20 + 137

// The subprocess is an actual binary child, not a PowerShell object pipeline.
func TestWindowsBinaryRelayHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv("SYSTEMS_BROKER_STREAM_HELPER") != "1" {
		return
	}
	digest := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(os.Stdout, os.Stderr, digest), os.Stdin, windowsRelayBytes); err != nil {
		os.Exit(2)
	}
	checksum := digest.Sum(nil)
	for _, stream := range []*os.File{os.Stdout, os.Stderr} {
		if _, err := stream.Write(checksum); err != nil {
			os.Exit(3)
		}
	}
	os.Exit(0)
}

func TestWindowsPowerShellOverlappedBinaryRelay(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	upload := windowsBinaryPayload(10<<20 + 19)
	uploadDigest := sha256.Sum256(upload)
	process := startWindowsStream(t, windowsBinaryRelayScript(executable, len(upload), uploadDigest), "")
	stderrDone := make(chan windowsRelayResult, 1)
	go func() {
		stderrDone <- consumeWindowsRelay(io.TeeReader(process.stderr, process.diagnostics))
	}()

	// A server-side flush waits until the first prefix byte has been consumed.
	// Keep the rest absent long enough to leave a real overlapped read pending.
	if _, err = process.stdin.Write(process.prefix[:1]); err != nil {
		t.Fatal(err)
	}
	if err = process.stdin.Sync(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err = process.stdin.Write(process.prefix[1:]); err != nil {
		t.Fatal(err)
	}
	process.requireStatus(t, "SB1 UPLOAD windows-stream")
	time.Sleep(20 * time.Millisecond)
	if _, err = process.stdin.Write(upload); err != nil {
		t.Fatalf("multi-megabyte upload: %v", err)
	}
	process.requireStatus(t, "SB_STREAM_SHA256 "+hex.EncodeToString(uploadDigest[:]))

	relay := windowsBinaryPayload(windowsRelayBytes)
	for index := range relay {
		relay[index] ^= 0xa7
	}
	relayDigest := sha256.Sum256(relay)
	written := make(chan error, 1)
	go func() {
		_, writeErr := process.stdin.Write(relay)
		written <- writeErr
	}()
	// The inherited stdout pipe has only 4096 bytes of space. Deliberately do
	// not read it yet: binary WriteFile must complete pending I/O, not drop it.
	time.Sleep(50 * time.Millisecond)
	select {
	case writeErr := <-written:
		t.Fatalf("relay bypassed output backpressure before stdout was drained: %v", writeErr)
	default:
	}
	stdout := consumeWindowsRelay(process.stdout)
	stderr := <-stderrDone
	writeErr := <-written
	waitErr := process.wait()
	if writeErr != nil || waitErr != nil {
		text, _ := process.diagnostics.snapshot()
		t.Fatalf("binary relay with stdin left open: write %v, wait %v; stderr %q", writeErr, waitErr, text)
	}
	for name, result := range map[string]windowsRelayResult{"stdout": stdout, "stderr": stderr} {
		if result.err != nil || result.digest != relayDigest || result.trailer != relayDigest || result.extra != 0 {
			t.Errorf("%s binary relay/hash changed: digest %x, trailer %x, extra %d, error %v",
				name, result.digest, result.trailer, result.extra, result.err)
		}
	}
	// Neither this test nor the helper sends EOF before PowerShell exits. Its
	// loader must cancel the pending input relay and release its event safely.
}

func TestWindowsPowerShellLoaderShellQuoting(t *testing.T) {
	t.Parallel()
	payload := windowsBinaryPayload(65536 + 13)
	script := `param([IO.Stream]$WireInput)
$Out=[BrokerBootstrapStream]::new(-11,$false)
try {
    $Buffer=New-Object byte[] ` + strconv.Itoa(len(payload)) + `
    $Count=0
    while($Count -lt $Buffer.Length){
        $Read=$WireInput.Read($Buffer,$Count,$Buffer.Length-$Count)
        if($Read -eq 0){throw 'Incomplete shell quoting payload'}
        $Count+=$Read
    }
    $Out.Write($Buffer,0,$Buffer.Length)
}finally{$Out.Dispose()}
`
	for _, shell := range []string{"cmd.exe", "powershell.exe"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			process := startWindowsStream(t, script, shell)
			stderrDone := make(chan error, 1)
			go func() {
				_, copyErr := io.Copy(process.diagnostics, process.stderr)
				stderrDone <- copyErr
			}()
			if _, err := process.stdin.Write(process.prefix); err != nil {
				t.Fatal(err)
			}
			if _, err := process.stdin.Write(payload); err != nil {
				t.Fatal(err)
			}
			actual := make([]byte, len(payload))
			if _, err := io.ReadFull(process.stdout, actual); err != nil {
				t.Fatal(err)
			}
			extra, readErr := io.Copy(io.Discard, process.stdout)
			waitErr := process.wait()
			stderrErr := <-stderrDone
			text, _ := process.diagnostics.snapshot()
			if readErr != nil || waitErr != nil || stderrErr != nil || extra != 0 ||
				process.context.Err() != nil || !bytes.Equal(actual, payload) || len(text) != 0 {
				t.Fatalf("%s changed binary loader transport: read %v, wait %v, stderr %v, extra %d, context %v; %q",
					shell, readErr, waitErr, stderrErr, extra, process.context.Err(), text)
			}
		})
	}
}

func TestWindowsPowerShellOverlappedInputFailures(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	upload := windowsBinaryPayload(10<<20 + 19)
	digest := sha256.Sum256(upload)
	for _, name := range []string{"truncated_prefix", "truncated_upload", "corrupt_upload"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkWindowsInputFailure(t, executable, name, upload, digest)
		})
	}
}

func checkWindowsInputFailure(t *testing.T, executable, name string, upload []byte, digest [sha256.Size]byte) {
	t.Helper()
	process := startWindowsStream(t, windowsBinaryRelayScript(executable, len(upload), digest), "")
	stderrDone := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(process.diagnostics, process.stderr)
		stderrDone <- copyErr
	}()
	want := writeWindowsInputFailure(t, process, name, upload)
	if name != "corrupt_upload" {
		if err := process.stdin.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := io.Copy(io.Discard, process.stdout); err != nil {
		t.Fatal(err)
	}
	waitErr := process.wait()
	if copyErr := <-stderrDone; copyErr != nil {
		t.Fatal(copyErr)
	}
	text, _ := process.diagnostics.snapshot()
	if waitErr == nil || process.context.Err() != nil || !strings.Contains(text, want) {
		t.Fatalf("native %s failure: wait %v, context %v, stderr %q", name, waitErr, process.context.Err(), text)
	}
	if strings.Contains(text, "#< CLIXML") {
		t.Fatalf("native %s error was serialized instead of readable text: %q", name, text)
	}
}

func writeWindowsInputFailure(t *testing.T, process *windowsStreamProcess, name string, upload []byte) string {
	t.Helper()
	switch name {
	case "truncated_prefix":
		if _, err := process.stdin.Write(process.prefix[:len(process.prefix)/2]); err != nil {
			t.Fatal(err)
		}
		return "Incomplete bootstrap script"
	case "truncated_upload", "corrupt_upload":
		if _, err := process.stdin.Write(process.prefix); err != nil {
			t.Fatal(err)
		}
		process.requireStatus(t, "SB1 UPLOAD windows-stream")
		data, want := upload[:1024], "Incomplete binary upload"
		if name == "corrupt_upload" {
			data = bytes.Clone(upload)
			data[len(data)/2] ^= 1
			want = "Remote binary SHA256 mismatch"
		}
		if _, err := process.stdin.Write(data); err != nil {
			t.Fatal(err)
		}
		return want
	default:
		t.Fatalf("unknown native input failure scenario %q", name)
		return ""
	}
}

type windowsRelayResult struct {
	digest  [sha256.Size]byte
	trailer [sha256.Size]byte
	extra   int64
	err     error
}

func consumeWindowsRelay(reader io.Reader) windowsRelayResult {
	var result windowsRelayResult
	digest := sha256.New()
	if _, result.err = io.CopyN(digest, reader, windowsRelayBytes); result.err != nil {
		return result
	}
	copy(result.digest[:], digest.Sum(nil))
	if _, result.err = io.ReadFull(reader, result.trailer[:]); result.err != nil {
		return result
	}
	result.extra, result.err = io.Copy(io.Discard, reader)
	return result
}

func windowsBinaryPayload(size int) []byte {
	pattern := make([]byte, 256)
	for index := range pattern {
		pattern[index] = byte(index)
	}
	return bytes.Repeat(pattern, (size+len(pattern)-1)/len(pattern))[:size]
}

type windowsStreamProcess struct {
	command     *exec.Cmd
	context     context.Context
	stdin       *os.File
	stdout      *bufio.Reader
	stderr      *os.File
	prefix      []byte
	diagnostics *boundedBuffer
	waited      bool
}

func startWindowsStream(t *testing.T, script, outerShell string) *windowsStreamProcess {
	t.Helper()
	argv, prefix := powershellStreamCommand(script)
	command, err := sshExecCommand(argv)
	if err != nil {
		t.Fatal(err)
	}
	if len(command) >= 8191 {
		t.Fatal("PowerShell loader exceeds cmd.exe command-line limit")
	}
	executable := "powershell.exe"
	switch outerShell {
	case "cmd.exe":
		executable = outerShell
		command = `cmd.exe /d /s /c "` + command + `"`
		if len(command) >= 8191 {
			t.Fatal("PowerShell loader exceeds cmd.exe command-line limit with shell wrapper")
		}
	case "powershell.exe":
		command, err = sshExecCommand(powershellCommand(command))
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	stdin, childInput := windowsOverlappedPipe(t, true)
	stdout, childOutput := windowsOverlappedPipe(t, false)
	stderr, childError := windowsOverlappedPipe(t, false)
	process := &windowsStreamProcess{
		command:     exec.CommandContext(ctx, executable),
		context:     ctx,
		stdin:       stdin,
		stdout:      bufio.NewReader(stdout),
		stderr:      stderr,
		prefix:      prefix,
		diagnostics: newBoundedBuffer(4096),
	}
	process.command.SysProcAttr = &syscall.SysProcAttr{CmdLine: command}
	process.command.Stdin = childInput
	process.command.Stdout = childOutput
	process.command.Stderr = childError
	if outerShell != "" {
		// A canceled outer shell must not leave its inner PowerShell behind.
		var terminate sync.Once
		var terminateErr error
		process.command.Cancel = func() error {
			terminate.Do(func() {
				cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
				defer stop()
				kill := exec.CommandContext(
					cleanup,
					"taskkill.exe",
					"/PID",
					strconv.Itoa(process.command.Process.Pid),
					"/T",
					"/F",
				)
				if killErr := kill.Run(); killErr != nil {
					terminateErr = process.command.Process.Kill()
				}
			})
			return terminateErr
		}
	}
	t.Cleanup(func() {
		cancel()
		if process.command.Process != nil && !process.waited {
			_ = process.command.Cancel()
			_ = process.command.Wait()
		}
	})
	if startErr := process.command.Start(); startErr != nil {
		t.Fatal(startErr)
	}
	for _, child := range []*os.File{childInput, childOutput, childError} {
		if closeErr := child.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	return process
}

func (process *windowsStreamProcess) requireStatus(t *testing.T, want string) {
	t.Helper()
	line, err := statusLine(process.stdout)
	if err != nil || line != want {
		text, _ := process.diagnostics.snapshot()
		t.Fatalf("native bootstrap status: got %q, want %q, error %v; stderr %q", line, want, err, text)
	}
}

func (process *windowsStreamProcess) wait() error {
	process.waited = true
	return process.command.Wait()
}

// The child endpoint, unlike an ordinary [exec.Cmd] pipe, is opened OVERLAPPED.
// The parent endpoint stays synchronous so Go never binds the inherited handle
// to an IO completion port or changes its completion-notification flags.
func windowsOverlappedPipe(t *testing.T, input bool) (*os.File, *os.File) {
	t.Helper()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	name := `\\.\pipe\systems-broker-stream-` + hex.EncodeToString(nonce[:])
	path, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	serverAccess, clientAccess := uint32(windows.PIPE_ACCESS_INBOUND), uint32(windows.GENERIC_WRITE)
	if input {
		serverAccess, clientAccess = windows.PIPE_ACCESS_OUTBOUND, windows.GENERIC_READ
	}
	server, err := windows.CreateNamedPipe(path, serverAccess|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	parent := os.NewFile(uintptr(server), name+"-parent")
	t.Cleanup(func() { _ = parent.Close() })
	client, err := windows.CreateFile(path, clientAccess, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		t.Fatal(err)
	}
	child := os.NewFile(uintptr(client), name+"-child")
	t.Cleanup(func() { _ = child.Close() })
	if err = windows.ConnectNamedPipe(server, nil); err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		t.Fatal(err)
	}
	return parent, child
}

func windowsBinaryRelayScript(executable string, size int, digest [sha256.Size]byte) string {
	return `param([IO.Stream]$WireInput)
$ErrorActionPreference='Stop'
$ProgressPreference='SilentlyContinue'
$Out=[BrokerBootstrapStream]::new(-11,$false)
$Err=[BrokerBootstrapStream]::new(-12,$false)
$Child=$null
try {
    $Bytes=[Text.Encoding]::ASCII.GetBytes("SB1 UPLOAD windows-stream"+[char]10)
    $Out.Write($Bytes,0,$Bytes.Length)
    $Hash=[Security.Cryptography.SHA256]::Create()
    try {
        $Buffer=New-Object byte[] 65536
        $Remaining=` + strconv.Itoa(size) + `
        while($Remaining -gt 0){
            $Count=$WireInput.Read($Buffer,0,[int][Math]::Min($Buffer.Length,$Remaining))
            if($Count -eq 0){throw 'Incomplete binary upload'}
            [void]$Hash.TransformBlock($Buffer,0,$Count,$Buffer,0)
            $Remaining-=$Count
        }
        [void]$Hash.TransformFinalBlock([byte[]]@(),0,0)
        $Actual=([BitConverter]::ToString($Hash.Hash)).Replace('-','').ToLowerInvariant()
        if($Actual -ne '` + hex.EncodeToString(digest[:]) + `'){throw 'Remote binary SHA256 mismatch'}
    }finally{$Hash.Dispose()}
    $Bytes=[Text.Encoding]::ASCII.GetBytes("SB_STREAM_SHA256 $Actual"+[char]10)
    $Out.Write($Bytes,0,$Bytes.Length)
    $Info=New-Object Diagnostics.ProcessStartInfo
    $Info.FileName=` + powershellQuote(executable) + `
    $Info.Arguments='-test.run=^TestWindowsBinaryRelayHelper$'
    $Info.EnvironmentVariables['SYSTEMS_BROKER_STREAM_HELPER']='1'
    $Info.UseShellExecute=$false;$Info.CreateNoWindow=$true
    $Info.RedirectStandardInput=$true;$Info.RedirectStandardOutput=$true;$Info.RedirectStandardError=$true
    $Child=[Diagnostics.Process]::Start($Info)
    $InputTask=$WireInput.CopyToAsync($Child.StandardInput.BaseStream,65536)
    $OutputTask=$Child.StandardOutput.BaseStream.CopyToAsync($Out,65536)
    $ErrorTask=$Child.StandardError.BaseStream.CopyToAsync($Err,65536)
    while(-not $Child.WaitForExit(100)){
        if($InputTask.IsCompleted){[void]($InputTask.GetAwaiter().GetResult());throw 'Input relay ended before binary child'}
    }
    if(-not $OutputTask.Wait(5000) -or -not $ErrorTask.Wait(5000)){throw 'Binary output drain deadline exceeded'}
    if($Child.ExitCode -ne 0){throw "Binary child exited $($Child.ExitCode)"}
}finally{
    if($Child){
        if(-not $Child.HasExited){$Child.Kill();[void]$Child.WaitForExit(5000)}
        $Child.Dispose()
    }
    $Out.Dispose();$Err.Dispose()
}
`
}

func TestWindowsBrokerStartInfoEnforcesAggregateUTF16Budget(t *testing.T) {
	t.Parallel()
	process := startWindowsStream(t, windowsBrokerBudgetScript(t), "")
	stderrDone := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(process.diagnostics, process.stderr)
		stderrDone <- copyErr
	}()
	if _, err := process.stdin.Write(process.prefix); err != nil {
		t.Fatal(err)
	}
	if err := process.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{
		"BOUNDARY", "ARGUMENT_LIMIT", "REJECTED", "ARGUMENT_LIMIT", "PACKAGE_REJECTED", "ARGUMENT_LIMIT", "FLAG_REJECTED",
	} {
		process.requireStatus(t, "SB_BUDGET "+status)
	}
	extra, readErr := io.Copy(io.Discard, process.stdout)
	waitErr := process.wait()
	stderrErr := <-stderrDone
	text, _ := process.diagnostics.snapshot()
	if readErr != nil || waitErr != nil || stderrErr != nil || extra != 0 || len(text) != 0 {
		t.Fatalf("native Windows argument budget: read %v, wait %v, stderr %v, extra %d; %q",
			readErr, waitErr, stderrErr, extra, text)
	}
}

func windowsBrokerBudgetScript(t *testing.T) string {
	t.Helper()
	_, function, found := strings.Cut(windowsLifecycleBody, "function New-BrokerStartInfo")
	if !found {
		t.Fatal("Windows broker start-info function missing")
	}
	function, _, found = strings.Cut(function, "function Start-Broker")
	if !found {
		t.Fatal("Windows broker start-info boundary missing")
	}
	return `param([IO.Stream]$WireInput)
$ErrorActionPreference='Stop'
$Out=[BrokerBootstrapStream]::new(-11,$false)
$Session=[IO.Path]::GetTempPath()
$FilesystemPolicy=[string]::new([char]97,16384)
$ServicePolicy=''
$PackagePolicy=[string]::new([char]99,4096)
$ProcessControl=$false
# The launcher always assigns $MaxLifetime; '0s' adds no --max-lifetime argument.
$MaxLifetime='0s'
function Status([string]$Value){
    $Bytes=[Text.Encoding]::ASCII.GetBytes("SB_BUDGET $Value"+[char]10)
    $Out.Write($Bytes,0,$Bytes.Length);$Out.Flush()
}
function New-BrokerStartInfo` + function + `
try {
    $Path='C:\a 𝄞\broker.exe'
    $Prefix='--stdio --filesystem-policy '+$FilesystemPolicy+' --service-control-policy '+' --package-policy '+$PackagePolicy
    $PolicyUnits=32767-($Path.Length+$Prefix.Length+4)
    $ServicePolicy=[string]::new([char]98,$PolicyUnits)
    $Info=New-BrokerStartInfo $Path
    $Expected='--stdio --filesystem-policy '+$FilesystemPolicy+' --service-control-policy '+$ServicePolicy+' --package-policy '+$PackagePolicy
    if($Info.Arguments -cne $Expected){throw 'Exact package launch argv changed'}
    if($Info.FileName -ne $Path -or ($Path.Length+$Info.Arguments.Length+4) -ne 32767){throw 'Exact boundary changed'}
    Status 'BOUNDARY'
    $ServicePolicy+='b'
    try{
        $null=New-BrokerStartInfo $Path
        throw 'Aggregate overflow accepted'
    }catch [ArgumentException]{
        if($_.Exception.ParamName -ne 'BrokerCommandLine'){throw}
        Status 'REJECTED'
    }
    $ServicePolicy=[string]::new([char]98,$PolicyUnits)
    $PackagePolicy+='c'
    try{
        $null=New-BrokerStartInfo $Path
        throw 'Package policy overflow accepted'
    }catch [ArgumentException]{
        if($_.Exception.ParamName -ne 'BrokerCommandLine'){throw}
        Status 'PACKAGE_REJECTED'
    }
    $PackagePolicy=$PackagePolicy.Substring(0,4096)
    $ProcessControl=$true
    try{
        $null=New-BrokerStartInfo $Path
        throw 'Process flag overflow accepted'
    }catch [ArgumentException]{
        if($_.Exception.ParamName -ne 'BrokerCommandLine'){throw}
        Status 'FLAG_REJECTED'
    }
}finally{$Out.Dispose()}
`
}
