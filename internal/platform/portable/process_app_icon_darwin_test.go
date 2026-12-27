//go:build darwin

//nolint:testpackage // Verify the source-only native application boundary.
package portable

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processicon"
)

func TestDarwinAppIconRejectsNonApplication(t *testing.T) {
	t.Parallel()
	if _, err := loadDarwinAppIcons(); err != nil {
		t.Fatalf("load native application icon APIs: %v", err)
	}
	api, err := loadDarwin()
	if err != nil {
		t.Fatal(err)
	}
	pid := int32(os.Getpid())
	executable, err := api.processExecutable(pid)
	if err != nil {
		t.Fatalf("read test process executable: %v", err)
	}
	if pngData, verified := lookupDarwinAppIcon(pid, executable, nil); verified || pngData != nil {
		t.Fatal("unbundled test process received native application art")
	}
	const launchd = 1
	executable, _ = api.processExecutable(launchd)
	if pngData, verified := lookupDarwinAppIcon(launchd, executable, nil); verified || pngData != nil {
		t.Fatal("launchd received native application art")
	}
	t.Logf("launchd (PID 1): executable visible=%t, no application art", executable != "")
}

func TestDarwinAppIconInstalledFinder(t *testing.T) {
	t.Parallel()
	if os.Getenv("BROKER_NATIVE_APP_ICON") != "1" {
		t.Skip("set BROKER_NATIVE_APP_ICON=1 in a logged-in macOS session with Finder running")
	}
	pid, executable := installedFinder(t)
	if !slices.Contains(darwinAppPIDHints(), pid) {
		t.Fatal("AppKit did not hint the operating system's active Finder process")
	}
	pngData, verified := lookupDarwinAppIcon(pid, executable, nil)
	if !verified || len(pngData) == 0 {
		t.Fatal("installed Finder did not provide native application art")
	}
	assertFinderRaster(t, pngData)
	if redrawn, stillVerified := lookupDarwinAppIcon(pid, executable, pngData); !stillVerified || redrawn != nil {
		t.Fatal("verified Finder lookup redrew cached artwork or lost membership")
	}
	// No kernel path can mean a permission denial. A populated cache must not
	// grant app art when verification fails, including for the right basename.
	for _, path := range []string{"", "/tmp/Finder"} {
		if art, pathVerified := lookupDarwinAppIcon(pid, path, pngData); pathVerified || art != nil {
			t.Fatal("cached Finder art bypassed missing or mismatched executable verification")
		}
	}
	t.Logf("Finder (PID %d): decoded 32×32 installed application icon (%d PNG bytes)", pid, len(pngData))
}

func TestDarwinAppIconFinderAcrossCuts(t *testing.T) {
	t.Parallel()
	if os.Getenv("BROKER_NATIVE_APP_ICON") != "1" {
		t.Skip("set BROKER_NATIVE_APP_ICON=1 in a logged-in macOS session with Finder running")
	}
	pid, _ := installedFinder(t)
	api, err := loadDarwin()
	if err != nil {
		t.Fatal(err)
	}
	store := processicon.NewStore()
	start := time.Now()
	var key string
	const cuts = 30
	for cut := range cuts {
		// Five-second cadence, without sleeping through the old cache deadlines.
		now := start.Add(time.Duration(cut) * 5 * time.Second)
		ctx := processicon.WithScan(t.Context(), store, now)
		records, processesErr := api.processes(ctx, nativeIdentity{}, nil, new(limitations), nil)
		if processesErr != nil {
			t.Fatal(processesErr)
		}
		i := slices.IndexFunc(records, func(record *v1.Record) bool {
			return record.GetProcess().GetRef().GetPid() == uint32(pid)
		})
		if i < 0 {
			t.Fatal("Finder disappeared from the verified native process table")
		}
		got := records[i].GetProcess().GetIconKey()
		if key == "" {
			if got == "" {
				continue
			}
			key = got
			assertFinderRaster(t, store.Asset(now, got))
		}
		if key != got || len(store.Asset(now, got)) == 0 {
			t.Fatalf("cut %d lost Finder's verified icon", cut)
		}
	}
	if key == "" {
		t.Fatal("the native process stream never discovered Finder artwork")
	}
	t.Logf("Finder (PID %d) retained verified art across %d native cuts", pid, cuts)
}

func installedFinder(t *testing.T) (int32, string) {
	t.Helper()
	api, err := loadDarwin()
	if err != nil {
		t.Fatal(err)
	}
	table, err := api.processTable(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Geteuid())
	for i := range table {
		info := &table[i]
		if info.Eproc.Ucred.Uid != uid || unix.ByteSliceToString(info.Proc.P_comm[:]) != "Finder" {
			continue
		}
		pid := info.Proc.P_pid
		executable, exeErr := api.processExecutable(pid)
		if exeErr == nil && executable == "/System/Library/CoreServices/Finder.app/Contents/MacOS/Finder" {
			return pid, executable
		}
	}
	t.Fatal("native conformance needs the installed Finder running as the test user")
	return 0, ""
}

func assertFinderRaster(t *testing.T, pngData []byte) {
	t.Helper()
	if !processicon.ValidPNG(pngData) {
		t.Fatal("native Finder PNG violates the wire raster contract")
	}
	icon, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		t.Fatalf("decode application icon: %v", err)
	}
	bounds := image.Rect(0, 0, 32, 32)
	if icon.Bounds() != bounds {
		t.Fatalf("icon bounds: got %v, want %v", icon.Bounds(), bounds)
	}
	blue := 0
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			r, g, b, a := icon.At(x, y).RGBA()
			if a > 0x8000 && b > r+0x1000 && b > g {
				blue++
			}
		}
	}
	if blue < bounds.Dx() {
		t.Fatal("rendered raster lacks Finder's signature blue")
	}
}
