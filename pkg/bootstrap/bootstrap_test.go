//nolint:testpackage // White-box fixtures verify validated snapshots, rooted files, and bounded SSH bootstrap internals.
package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

func testOptions() *Options {
	return &Options{
		Address:     "localhost:22",
		ArtifactDir: ".",
		Manifest:    testManifest([]byte("artifact")),
		SSHConfig: &ssh.ClientConfig{
			User:            "test",
			HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return nil },
		},
	}
}

func TestOptionsSecurityLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*Options)
	}{
		{"nil-config", func(o *Options) { o.SSHConfig = nil }},
		{"host-key-required", func(o *Options) { o.SSHConfig.HostKeyCallback = nil }},
		{"user-required", func(o *Options) { o.SSHConfig.User = "" }},
		{"address-required", func(o *Options) { o.Address = "localhost" }},
		{"signature-required", func(o *Options) { o.RequireSignature = true }},
		{"release-signature-required", func(o *Options) { o.RequireReleaseSignature = true }},
		{"relative-directory", func(o *Options) { o.RemoteDirs = []string{"relative"} }},
		{"control-directory", func(o *Options) { o.RemoteDirs = []string{"/tmp/a\nb"} }},
		{"too-many-directories", func(o *Options) { o.RemoteDirs = make([]string, 9) }},
		{"unsafe-owner", func(o *Options) { o.OwnerID = "owner;id" }},
		{"huge-artifact", func(o *Options) { o.MaxArtifactBytes = maxArtifactBytes + 1 }},
		{"negative-timeout", func(o *Options) { o.BootstrapTimeout = -1 }},
		{"unbounded-timeout", func(o *Options) { o.CleanupTimeout = time.Hour }},
		{"keep-without-reference", func(o *Options) { o.Keep = KeepOptions{Enabled: true} }},
		{
			"keep-with-a-host-name",
			func(o *Options) { o.Keep = KeepOptions{Enabled: true, Reference: "pve1.example.org"} },
		},
		{"keep-with-capitals", func(o *Options) {
			o.Keep = KeepOptions{Enabled: true, Reference: "00112233445566778899AABBCCDDEEFF"}
		}},
		{"negative-stale", func(o *Options) { o.StaleLimit = -1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := testOptions()
			tc.mutate(o)
			o.DialContext = func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("invalid options reached network")
				return nil, errors.New("unexpected dial")
			}
			if _, err := Connect(context.Background(), o); err == nil {
				t.Fatal("unsafe options accepted")
			}
		})
	}
	a, err := normalize(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	b, err := normalize(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if a.Keep.Enabled || a.OwnerID != b.OwnerID || a.StaleLimit != 128 ||
		a.Protocol != (ProtocolRange{Min: 1, Max: 1}) {
		t.Fatal("insecure or unstable defaults")
	}
}

func TestDialHonorsContextDuringSSHHandshake(t *testing.T) {
	t.Parallel()
	local, remote := net.Pipe()
	t.Cleanup(func() { _ = local.Close(); _ = remote.Close() })
	options := testOptions()
	o := &SSHOptions{Address: options.Address, SSHConfig: options.SSHConfig}
	called := make(chan struct{})
	o.DialContext = func(context.Context, string, string) (net.Conn, error) { close(called); return local, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		transport, dialErr := OpenSSH(ctx, o)
		if transport != nil {
			_ = transport.Close()
		}
		result <- dialErr
	}()
	<-called
	cancel()
	select {
	case handshakeErr := <-result:
		if !errors.Is(handshakeErr, context.Canceled) {
			t.Fatalf("handshake cancellation: %v", handshakeErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SSH handshake ignored cancellation")
	}
}

func TestLocalArtifactIntegrityAndRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := []byte("immutable release data")
	manifest := testManifest(data)
	a := &manifest.Artifacts[0]
	if err := os.WriteFile(filepath.Join(dir, a.Name), data, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := openArtifact(context.Background(), dir, a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(file)
	_ = file.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("verified file was not rewound: %q %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if canceledFile, cancelErr := openArtifact(ctx, dir, a); !errors.Is(cancelErr, context.Canceled) {
		if canceledFile != nil {
			_ = canceledFile.Close()
		}
		t.Fatalf("hashing ignored context: %v", cancelErr)
	}
	if writeErr := os.WriteFile(filepath.Join(dir, a.Name), []byte("corrupted release data"), 0600); writeErr != nil {
		t.Fatal(writeErr)
	}
	if corruptFile, corruptErr := openArtifact(context.Background(), dir, a); corruptErr == nil {
		_ = corruptFile.Close()
		t.Fatal("corrupt local artifact accepted")
	}
	if runtime.GOOS == "windows" {
		return
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if outsideErr := os.WriteFile(outside, data, 0600); outsideErr != nil {
		t.Fatal(outsideErr)
	}
	if removeErr := os.Remove(filepath.Join(dir, a.Name)); removeErr != nil {
		t.Fatal(removeErr)
	}
	if symlinkErr := os.Symlink(outside, filepath.Join(dir, a.Name)); symlinkErr != nil {
		t.Fatal(symlinkErr)
	}
	if escapedFile, escapeErr := openArtifact(context.Background(), dir, a); escapeErr == nil {
		_ = escapedFile.Close()
		t.Fatal("artifact escaped ArtifactDir through symlink")
	}
}

func TestDiscoveryAndBinaryStatusBoundary(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"SB_DISCOVERY_V1\nlinux\namd64\n6.1\n", "SB_DISCOVERY_V1\r\nwindows\r\narm64\r\n10.0\r\n"} {
		if _, err := parseDiscovery(text); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range []string{
		"banner\nSB_DISCOVERY_V1\nlinux\namd64\n6\n", "SB_DISCOVERY_V1\nlinux\n$(id)\n6\n", "SB_DISCOVERY_V1\nlinux\namd64\n6\x00\n",
		"SB_DISCOVERY_V1\nplan9\namd64\n4\n",
	} {
		// A target that answers, but not as a supported platform, is a mismatch
		// that repeats; a caller tells it apart from a transport failure.
		if _, err := parseDiscovery(text); !errors.Is(err, ErrUnsupportedTarget) {
			t.Fatalf("untrusted discovery accepted or not a target mismatch: %q %v", text, err)
		}
	}
	payload := []byte{0, 255, 10, 0, 42}
	reader := bufio.NewReader(bytes.NewReader(append([]byte("SB1 RUN token\n"), payload...)))
	line, err := statusLine(reader)
	if err != nil || line != "SB1 RUN token" {
		t.Fatalf("status: %q %v", line, err)
	}
	got, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("bootstrap consumed protocol bytes: %x %v", got, err)
	}
	if _, statusErr := statusLine(
		bufio.NewReader(strings.NewReader(strings.Repeat("x", 257) + "\n")),
	); statusErr == nil {
		t.Fatal("oversized status accepted")
	}
}

func TestBoundedDiagnosticsConcurrent(t *testing.T) {
	t.Parallel()
	buffer := newBoundedBuffer(4096)
	chunk := bytes.Repeat([]byte{'x'}, 31)
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			for range 128 {
				if n, err := buffer.Write(chunk); err != nil || n != len(chunk) {
					t.Errorf("stderr was not drained: %d %v", n, err)
				}
			}
		})
	}
	group.Wait()
	text, truncated := buffer.snapshot()
	if len(text) != 4096 || !truncated {
		t.Fatalf("stderr bound: %d %v", len(text), truncated)
	}
}

func TestPowerShellLoaderBoundAndQuoting(t *testing.T) {
	t.Parallel()
	script := strings.Repeat("# controlled script\n", 2000)
	argv, payload := powershellStreamCommand(script)
	command, err := sshExecCommand(argv)
	if err != nil {
		t.Fatal(err)
	}
	if len(command) >= 8191 || string(payload) != script {
		t.Fatal("PowerShell loader exceeded cmd.exe limit or changed payload")
	}
	value := "a';&$b\u2018\u2019"
	quoted := powershellQuote(value)
	const prefix = "([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('"
	const suffix = "')))"
	if !strings.HasPrefix(quoted, prefix) || !strings.HasSuffix(quoted, suffix) {
		t.Fatalf("PowerShell data expression: %s", quoted)
	}
	encoded := strings.TrimSuffix(strings.TrimPrefix(quoted, prefix), suffix)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || string(decoded) != value || strings.ContainsAny(quoted, "\u2018\u2019") {
		t.Fatalf("PowerShell path did not remain encoded data: %q %v", decoded, err)
	}
}

func FuzzBootstrapStatus(f *testing.F) {
	f.Add([]byte("SB1 RUN token\n\x00\xff"))
	f.Add(bytes.Repeat([]byte{'a'}, 8193))
	f.Fuzz(func(t *testing.T, data []byte) {
		line, err := statusLine(bufio.NewReaderSize(bytes.NewReader(data), bootstrapOutputLimit))
		if err == nil && len(line) > 256 {
			t.Fatal("status exceeds configured limit")
		}
	})
}

func BenchmarkBoundedDiagnostics(b *testing.B) {
	buffer := newBoundedBuffer(stderrLimit)
	data := bytes.Repeat([]byte{'d'}, 1024)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		if _, err := buffer.Write(data); err != nil {
			b.Fatal(err)
		}
	}
}

func TestManagementAuthoritySnapshotAndDefaults(t *testing.T) {
	t.Parallel()
	empty, err := normalize(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	requireNoLaunchAuthority(t, empty)
	options := testOptions()
	options.FilesystemRoots = []filesystem.RootGrant{{ID: "selected", Path: "/selected", ReadContent: true}}
	options.ServiceGrants = []servicecontrol.Grant{{
		Manager: "systemd", Scope: "system", Units: []string{"example.service"},
		Actions: []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART},
	}}
	options.AllowProcessControl = true
	options.AllowDeviceDetails = true
	options.AllowProcessDetail = true
	options.AllowProcessInventory = true
	options.AllowProcessIcons = true
	options.AllowServiceProcesses = true
	options.AllowLogs = true
	options.PackageManagement = packagecontrol.Policy{
		OwnerSocket: "/private/package-owner.sock", AllowCatalogue: true, AllowQueries: true, AllowUpgrades: true,
	}
	normalized, err := normalize(options)
	if err != nil {
		t.Fatal(err)
	}
	filesystemPolicy, err := filesystem.EncodePolicy(options.FilesystemRoots)
	if err != nil {
		t.Fatal(err)
	}
	servicePolicy, err := servicecontrol.EncodePolicy(options.ServiceGrants)
	if err != nil {
		t.Fatal(err)
	}
	packagePolicy, err := packagecontrol.EncodePolicy(options.PackageManagement)
	if err != nil {
		t.Fatal(err)
	}
	options.FilesystemRoots[0].Path = "/changed"
	options.ServiceGrants[0].Units[0] = "changed.service"
	options.ServiceGrants[0].Actions[0] = v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP
	options.ServiceGrants[0].Actions = append(
		options.ServiceGrants[0].Actions,
		v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START,
	)
	options.AllowProcessControl = false
	options.AllowDeviceDetails = false
	options.AllowProcessDetail = false
	options.AllowProcessInventory = false
	options.AllowProcessIcons = false
	options.AllowServiceProcesses = false
	options.AllowLogs = false
	options.PackageManagement = packagecontrol.Policy{OwnerSocket: "/private/changed.sock"}
	requireSnapshotAuthority(t, normalized, filesystemPolicy, servicePolicy, packagePolicy)
	const token = "snapshot"
	requireWindowsConfigSnapshot(t, windowsConfig(normalized, token), filesystemPolicy, servicePolicy, packagePolicy)
	requireRawURLPolicyArgument(t, filesystemPolicy)
	requireRawURLPolicyArgument(t, servicePolicy)
	requireRawURLPolicyArgument(t, packagePolicy)
	requireWindowsLauncherArguments(t)
}

func requireNoLaunchAuthority(t *testing.T, empty *normalizedOptions) {
	t.Helper()
	if empty.ServicePolicy != "" || empty.ProcessControl || empty.DeviceDetails || empty.ProcessDetail ||
		empty.ProcessInventory || empty.ProcessIcons || empty.ServiceProcesses || empty.Logs ||
		empty.FilesystemPolicy != "" || empty.PackagePolicy != "" {
		t.Fatal("empty options granted launch authority")
	}
}

func requireSnapshotAuthority(
	t *testing.T, normalized *normalizedOptions, filesystemPolicy, servicePolicy, packagePolicy string,
) {
	t.Helper()
	if normalized.FilesystemPolicy != filesystemPolicy || normalized.ServicePolicy != servicePolicy ||
		normalized.PackagePolicy != packagePolicy || !normalized.ProcessControl || !normalized.DeviceDetails ||
		!normalized.ProcessDetail || !normalized.ProcessInventory || !normalized.ProcessIcons ||
		!normalized.ServiceProcesses || !normalized.Logs {
		t.Fatal("caller mutation changed normalized launch authority")
	}
}

func requireWindowsConfigSnapshot(t *testing.T, config, filesystemPolicy, servicePolicy, packagePolicy string) {
	t.Helper()
	for _, line := range []string{
		"$ServicePolicy=" + powershellQuote(servicePolicy) + "\n",
		"$FilesystemPolicy=" + powershellQuote(filesystemPolicy) + "\n",
		"$PackagePolicy=" + powershellQuote(packagePolicy) + "\n",
		"$ProcessControl=$true\n",
		"$DeviceDetails=$true\n",
		"$ProcessDetail=$true\n",
		"$ProcessInventory=$true\n",
		"$ProcessIcons=$true\n",
		"$ServiceProcesses=$true\n",
		"$Logs=$true\n",
	} {
		if !strings.Contains(config, line) {
			t.Fatal("Windows configuration did not retain encoded policy snapshot")
		}
	}
	if strings.Contains(config, "changed.service") {
		t.Fatal("Windows configuration did not retain encoded policy snapshot")
	}
}

func requireWindowsLauncherArguments(t *testing.T) {
	t.Helper()
	for _, fixed := range []string{
		"$Info.Arguments='--stdio'",
		"if($ServicePolicy){$Info.Arguments+=' --service-control-policy '+$ServicePolicy}",
		"if($PackagePolicy){$Info.Arguments+=' --package-policy '+$PackagePolicy}",
		"if($ProcessControl){$Info.Arguments+=' --allow-process-control'}",
		"if($DeviceDetails){$Info.Arguments+=' --allow-device-details'}",
		"if($ProcessDetail){$Info.Arguments+=' --allow-process-detail'}",
		"if($ProcessInventory){$Info.Arguments+=' --allow-process-inventory'}",
		"if($ProcessIcons){$Info.Arguments+=' --allow-process-icons'}",
		"if($ServiceProcesses){$Info.Arguments+=' --allow-service-processes'}",
		"if($Logs){$Info.Arguments+=' --allow-logs'}",
		"$Info.UseShellExecute=$false",
	} {
		if !strings.Contains(windowsLifecycleBody, fixed) {
			t.Fatalf("Windows launcher lost fixed native argument boundary: %s", fixed)
		}
	}
}

// TestDriveTopologyAuthorityIsSeparate checks that the drive topology grant
// defaults off, is snapshotted, and reaches the Windows launcher on its own.
func TestDriveTopologyAuthorityIsSeparate(t *testing.T) {
	t.Parallel()
	options := testOptions()
	options.AllowDeviceDetails = true
	empty, err := normalize(options)
	if err != nil {
		t.Fatal(err)
	}
	if empty.DriveTopology || strings.Contains(windowsConfig(empty, "snapshot"), "$DriveTopology=$true\n") {
		t.Fatal("device details granted drive topology")
	}
	options.AllowDriveTopology = true
	normalized, err := normalize(options)
	if err != nil {
		t.Fatal(err)
	}
	options.AllowDriveTopology = false
	if !normalized.DriveTopology || !strings.Contains(windowsConfig(normalized, "snapshot"), "$DriveTopology=$true\n") {
		t.Fatal("drive topology grant was not snapshotted")
	}
	if !strings.Contains(windowsLifecycleBody, "if($DriveTopology){$Info.Arguments+=' --allow-drive-topology'}") {
		t.Fatal("Windows launcher lost the drive topology argument")
	}
}

// TestEnclosureQueryAuthorityIsSeparate: SES commands need their own grant,
// default off, and only together with drive topology.
func TestEnclosureQueryAuthorityIsSeparate(t *testing.T) {
	t.Parallel()
	options := testOptions()
	options.AllowDriveTopology = true
	passive, err := normalize(options)
	if err != nil {
		t.Fatal(err)
	}
	if passive.EnclosureQueries || strings.Contains(windowsConfig(passive, "snapshot"), "$EnclosureQueries=$true\n") {
		t.Fatal("drive topology granted enclosure queries")
	}
	options.AllowEnclosureQueries = true
	active, err := normalize(options)
	if err != nil || !active.EnclosureQueries ||
		!strings.Contains(windowsConfig(active, "snapshot"), "$EnclosureQueries=$true\n") ||
		!strings.Contains(
			windowsLifecycleBody,
			"if($EnclosureQueries){$Info.Arguments+=' --allow-enclosure-queries'}",
		) {
		t.Fatalf("enclosure query grant was not snapshotted: %v", err)
	}
	options.AllowDriveTopology = false
	if _, err = normalize(options); err == nil {
		t.Fatal("enclosure queries were accepted without drive topology")
	}
}

func requireRawURLPolicyArgument(t *testing.T, policy string) {
	t.Helper()
	for _, character := range policy {
		if (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') &&
			(character < '0' || character > '9') && character != '-' && character != '_' {
			t.Fatal("launch policy is not raw URL-base64 argument data")
		}
	}
}

func TestInvalidServiceAuthorityStopsBeforeDial(t *testing.T) {
	t.Parallel()
	options := testOptions()
	options.ServiceGrants = []servicecontrol.Grant{{
		Manager: "systemd", Scope: "system", Units: []string{"*.service"},
		Actions: []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART},
	}}
	options.DialContext = func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("invalid service authority reached network")
		return nil, errors.New("unexpected dial")
	}
	_, err := Connect(t.Context(), options)
	if !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid service authority did not fail validation: %v", err)
	}
}

func TestInvalidPackageAuthorityStopsBeforeDial(t *testing.T) {
	t.Parallel()
	for name, policy := range map[string]packagecontrol.Policy{
		"queries without owner": {AllowQueries: true},
		"upgrade without query": {OwnerSocket: "/private/package-owner.sock", AllowUpgrades: true},
		"relative owner":        {OwnerSocket: "package-owner.sock"},
		"control owner":         {OwnerSocket: "/private/package-owner\n.sock"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options := testOptions()
			options.PackageManagement = policy
			options.DialContext = func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("invalid package authority reached network")
				return nil, errors.New("unexpected dial")
			}
			if _, err := Connect(t.Context(), options); !errors.Is(err, os.ErrInvalid) {
				t.Fatalf("invalid package authority did not fail validation: %v", err)
			}
		})
	}
}

func TestPackageAuthorityNormalizationDoesNotMutateCaller(t *testing.T) {
	t.Parallel()
	for _, policy := range []packagecontrol.Policy{
		{},
		{AllowCatalogue: true},
		{OwnerSocket: "/private/package-owner.sock"},
		{OwnerSocket: "/private/package-owner.sock", AllowQueries: true, AllowUpgrades: true},
	} {
		options := testOptions()
		options.PackageManagement = policy
		options.RemoteDirs = []string{"/private/operator-deploy"}
		options.Keep = KeepOptions{Enabled: true, Reference: "00112233445566778899aabbccddeeff"}
		normalized, err := normalize(options)
		if err != nil {
			t.Fatal(err)
		}
		if options.PackageManagement != policy {
			t.Fatal("normalization mutated caller-owned package settings")
		}
		decoded, err := packagecontrol.DecodePolicy(normalized.PackagePolicy)
		if err != nil || decoded != policy {
			t.Fatalf("deployment settings changed explicit package authority: %+v, %v", decoded, err)
		}
	}
}

func TestWindowsArgumentLimitRetainsAuthorityError(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		status string
	}{
		{"before upload", "SB1 ARGUMENT_LIMIT token\n"},
		{"fallback after cache", "SB1 CACHE token\nSB1 ARGUMENT_LIMIT token\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			watch := newWatchdog(func(error) {}, time.Now, time.Second)
			defer watch.close()
			connection := &Connection{
				reader: bufio.NewReader(strings.NewReader(test.status)),
				stderr: newBoundedBuffer(stderrLimit),
				wd:     watch,
			}
			err := connection.transfer(t.Context(), &normalizedOptions{}, nil, nil, "token")
			var status *Error
			if !errors.Is(err, os.ErrInvalid) || !errors.As(err, &status) || status.Stage != "authority" {
				t.Fatalf("Windows argument budget lost its structured startup error: %v", err)
			}
		})
	}
}
