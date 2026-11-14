//nolint:testpackage // Native Windows fixtures exercise the generated loader through inherited overlapped handles.
package bootstrap

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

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
	command, prefix := powershellStreamCommand(script)
	command = traceWindowsLoader(t, command)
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
		command = powershellCommand(command)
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
				if err := kill.Run(); err != nil {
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
	if err := process.command.Start(); err != nil {
		t.Fatal(err)
	}
	traceWindowsCompiler(t, process.command)
	for _, child := range []*os.File{childInput, childOutput, childError} {
		if err := child.Close(); err != nil {
			t.Fatal(err)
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

// This temporary diagnostic records cold ARM phases outside inherited stdio.
func traceWindowsLoader(t *testing.T, command string) string {
	t.Helper()
	if runtime.GOARCH != "arm64" {
		return command
	}
	path := filepath.Join(t.TempDir(), "loader-phases.log")
	t.Cleanup(func() {
		data, err := os.ReadFile(path)
		t.Logf("cold ARM loader phases: %v\n%s", err, data)
		entries, listErr := os.ReadDir(filepath.Dir(path))
		t.Logf("cold ARM compiler files: %v", listErr)
		for _, entry := range entries {
			t.Logf("compiler file %s", entry.Name())
			switch filepath.Ext(entry.Name()) {
			case ".out", ".err", ".cmdline":
				text, readErr := os.ReadFile(filepath.Join(filepath.Dir(path), entry.Name()))
				const maxDiagnosticText = 64 << 10
				if len(text) > maxDiagnosticText {
					text = text[:maxDiagnosticText]
				}
				t.Logf("compiler file %s: %v\n%s", entry.Name(), readErr, text)
			}
		}
	})
	loader := decodeWindowsTraceLoader(t, command)
	pathValue := powershellQuote(path)
	trace := "function Trace-Loader([string]$Phase){[IO.File]::AppendAllText(" + pathValue +
		",[DateTime]::UtcNow.ToString('o')+' '+$Phase+[Environment]::NewLine)}\n"
	loader = trace + `Trace-Loader ('entered pid='+$PID+' bits='+([IntPtr]::Size*8))
Trace-Loader ('PSHOME='+$PSHOME)
Trace-Loader ('PSModulePath='+$env:PSModulePath)
Trace-Loader ('CLR='+[Environment]::Version+' runtime='+[Runtime.InteropServices.RuntimeEnvironment]::GetRuntimeDirectory())
Trace-Loader ('LanguageMode='+$ExecutionContext.SessionState.LanguageMode)
Trace-Loader ('ZapDisable='+$env:COMPlus_ZapDisable+' ProfilingEnabled='+$env:COR_ENABLE_PROFILING)
` + loader
	loader = strings.Replace(
		loader,
		"Microsoft.PowerShell.Utility\\Add-Type -TypeDefinition @'",
		"$Compiler.TempFiles=[CodeDom.Compiler.TempFileCollection]::new("+powershellQuote(filepath.Dir(path))+
			",$true)\nTrace-Loader ('codedom-base='+$Compiler.TempFiles.BasePath)\n$NativeSource=@'",
		1,
	)
	loader = strings.Replace(
		loader,
		"'@ -CompilerParameters $Compiler\n",
		`'@
$Pipeline=$null
try {
Trace-Loader 'before-pipeline-create'
$Pipeline={Microsoft.PowerShell.Utility\Add-Type -TypeDefinition $NativeSource -CompilerParameters $Compiler}.GetSteppablePipeline()
Trace-Loader 'pipeline-created'
$Pipeline.Begin($false)
Trace-Loader 'parameters-bound'
[void]$Pipeline.Process()
Trace-Loader 'process-complete'
[void]$Pipeline.End()
Trace-Loader 'compiled'
}catch{Trace-Loader ('compile-error='+$_.Exception.ToString());throw}
finally{if($null -ne $Pipeline){$Pipeline.Dispose()}}
`,
		1,
	)
	loader = strings.Replace(
		loader,
		"[Console]::InputEncoding=",
		"Trace-Loader 'before-encoding'\n[Console]::InputEncoding=",
		1,
	)
	loader = strings.Replace(
		loader,
		"$s=[BrokerBootstrapStream]::new",
		"Trace-Loader 'encoding-set'\n$s=[BrokerBootstrapStream]::new",
		1,
	)
	loader = strings.Replace(loader, "\ntry {\n$b=", "\nTrace-Loader 'stdin-created'\ntry {\n$b=", 1)
	loader = strings.Replace(
		loader,
		"& ([ScriptBlock]::Create([Text.Encoding]::UTF8.GetString($b)))",
		"Trace-Loader 'prefix-complete'\n& ([ScriptBlock]::Create([Text.Encoding]::UTF8.GetString($b)))",
		1,
	)
	return encodeWindowsTraceLoader(t, loader)
}

func decodeWindowsTraceLoader(t *testing.T, command string) string {
	t.Helper()
	_, encoded, ok := strings.Cut(command, "FromBase64String('")
	if !ok {
		t.Fatal("diagnostic loader has no compressed source")
	}
	encoded, _, ok = strings.Cut(encoded, "')")
	if !ok {
		t.Fatal("diagnostic loader has no compressed source terminator")
	}
	compressed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	const maxTraceSource = 256 << 10
	data, err := io.ReadAll(io.LimitReader(reader, maxTraceSource+1))
	if err != nil || len(data) > maxTraceSource {
		t.Fatalf("diagnostic loader source: bytes=%d error=%v", len(data), err)
	}
	return string(data)
}

func encodeWindowsTraceLoader(t *testing.T, loader string) string {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write([]byte(loader)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(compressed.Bytes())
	launcher := "& ([ScriptBlock]::Create([Text.Encoding]::UTF8.GetString([IO.BinaryReader]::new(" +
		"[IO.Compression.GZipStream]::new([IO.MemoryStream]::new([Convert]::FromBase64String('" + encoded + "'))," +
		"[IO.Compression.CompressionMode]::Decompress)).ReadBytes(" + strconv.Itoa(len(loader)) + "))))"
	return "powershell.exe -NoLogo -NoProfile -NonInteractive -OutputFormat Text -Command \"" + launcher + "\""
}

func traceWindowsCompiler(t *testing.T, command *exec.Cmd) {
	t.Helper()
	if runtime.GOARCH != "arm64" {
		return
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var diagnostic string
	captureStack := t.Name() == "TestWindowsPowerShellOverlappedBinaryRelay"
	go func() {
		defer close(done)
		timer := time.NewTimer(10 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
			diagnostic = windowsCompilerProcesses(uint32(command.Process.Pid))
			if captureStack {
				diagnostic += windowsManagedStack(ctx, command.Process)
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		t.Logf("cold ARM compiler process snapshot:\n%s", diagnostic)
	})
}

func windowsManagedStack(parent context.Context, target *os.Process) string {
	path := os.Getenv("SYSTEMS_BROKER_CLR_STACK_TOOL")
	if path == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	output := newBoundedBuffer(64 << 10)
	probe := exec.CommandContext(ctx, path, strconv.Itoa(target.Pid))
	probe.Stdout = output
	probe.Stderr = output
	err := probe.Run()
	text, truncated := output.snapshot()
	if err != nil {
		// A killed or crashing diagnostic cannot run Dispose to resume its target.
		// Kill only the original, owned child through its retained process handle.
		killErr := target.Kill()
		return fmt.Sprintf("\nmanaged stack diagnostic failed: probe=%v context=%v target_kill=%v truncated=%t\n%s",
			err, ctx.Err(), killErr, truncated, text)
	}
	return fmt.Sprintf("\nmanaged stack diagnostic: truncated=%t\n%s", truncated, text)
}

type windowsCompilerEntry struct {
	pid, parent uint32
	name        string
}

func windowsCompilerProcesses(pid uint32) string {
	entries, err := windowsCompilerEntries()
	if err != nil {
		return err.Error()
	}
	var result strings.Builder
	queue := []uint32{pid}
	seen := map[uint32]bool{pid: true}
	for len(queue) != 0 {
		current := queue[0]
		queue = queue[1:]
		fmt.Fprintln(&result, windowsCompilerProcess(current))
		for _, entry := range entries {
			if entry.parent == current && !seen[entry.pid] {
				seen[entry.pid] = true
				queue = append(queue, entry.pid)
				fmt.Fprintf(&result, "parent=%d child=%d executable=%s\n", current, entry.pid, entry.name)
			}
		}
	}
	return result.String()
}

func windowsCompilerEntries() ([]windowsCompilerEntry, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("compiler process snapshot: %w", err)
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var entries []windowsCompilerEntry
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if len(entries) >= 4096 {
			return nil, errors.New("compiler process snapshot exceeded bound")
		}
		entries = append(entries, windowsCompilerEntry{
			pid: entry.ProcessID, parent: entry.ParentProcessID, name: windows.UTF16ToString(entry.ExeFile[:]),
		})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("compiler process enumeration: %w", err)
	}
	return entries, nil
}

func windowsCompilerProcess(pid uint32) string {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Sprintf("pid=%d open=%v", pid, err)
	}
	defer windows.CloseHandle(process)
	var machine, native uint16
	architectureErr := windows.IsWow64Process2(process, &machine, &native)
	var created, exited, kernel, user windows.Filetime
	timesErr := windows.GetProcessTimes(process, &created, &exited, &kernel, &user)
	kernelTicks := uint64(kernel.HighDateTime)<<32 | uint64(kernel.LowDateTime)
	userTicks := uint64(user.HighDateTime)<<32 | uint64(user.LowDateTime)
	return fmt.Sprintf(
		"pid=%d machine=%#x native=%#x architecture_error=%v kernel_100ns=%d user_100ns=%d times_error=%v",
		pid,
		machine,
		native,
		architectureErr,
		kernelTicks,
		userTicks,
		timesErr,
	)
}
