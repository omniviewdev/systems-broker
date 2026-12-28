package packages_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxInputBytes       = 64 << 20
	maxLineBytes        = 64 << 10
	maxFieldBytes       = 1 << 20
	maxFields           = 256
	maxStatusBytes      = 128
	maxDescriptionBytes = 16 << 10
	maxPackages         = 65536
)

const nativeFixture = `Package: libsample
Status: deinstall ok config-files
Architecture: amd64
Version: 1:2.0~rc1-3+b1
Multi-Arch: same
Depends: libc6 (>= 2.36),
 another-package
Description: residual package summary
 Long description.
 .
  preformatted text

Package: libsample
Status: install reinstreq half-configured
Architecture: i386
Version: 1:2.0~rc1-3+b1
Description: broken multiarch package
	Tabbed continuation.

Package: removed-package
Status: purge ok not-installed

`

func fixtureProbe(t *testing.T, content string) (*packages.Probe, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "status")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return packages.New(packages.Options{DatabasePath: path}), path
}

// skipHeldReplacementOnWindows skips a test of the POSIX race in which a
// package manager renames a new database over the file a collector holds.
// Windows refuses that rename while the file is open without
// FILE_SHARE_DELETE, as [os.Open] opens it, so the race cannot occur there.
func skipHeldReplacementOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not rename over a file held open without FILE_SHARE_DELETE")
	}
}

func requireCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	native, ok := errors.AsType[*extension.Error](err)
	if !ok || native.Code != code {
		t.Fatalf("wanted %s, got %v", code, err)
	}
}

func collectFixture(t *testing.T, p *packages.Probe, request *v1.Request) *v1.Batch {
	t.Helper()
	batch, err := p.Collect(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func requireQualifiedPackages(t *testing.T, records []*v1.Record, scope string) {
	t.Helper()
	for _, record := range records {
		native := record.GetInstalledPackage()
		if native.Description != nil || native.GetProvider() != "dpkg" || native.GetScope() != scope ||
			!strings.HasPrefix(record.GetId(), "dpkg/"+scope+"/") || len(native.GetProviderRevision()) != 32 {
			t.Fatalf("record lost provider qualification or optionality: %v", record)
		}
	}
}

func TestNativeDiskFixturePreservesResidualBrokenAndMultiarchStates(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, nativeFixture)
	batch := collectFixture(t, p, nil)
	if len(batch.GetRecords()) != 3 {
		t.Fatalf("native entries were lost: %v", batch.GetRecords())
	}
	residual := batch.GetRecords()[0].GetInstalledPackage()
	broken := batch.GetRecords()[1].GetInstalledPackage()
	removed := batch.GetRecords()[2].GetInstalledPackage()
	scope := residual.GetScope()
	if !strings.HasPrefix(scope, "database:") {
		t.Fatalf("explicit database scope is not qualified: %q", scope)
	}
	if residual.GetState() != "config-files" || residual.GetDesiredState() != "deinstall" ||
		residual.GetErrorState() != "ok" {
		t.Fatalf("residual state was flattened: %v", residual)
	}
	if broken.GetState() != "half-configured" || broken.GetDesiredState() != "install" ||
		broken.GetErrorState() != "reinstreq" {
		t.Fatalf("broken state was flattened: %v", broken)
	}
	if residual.GetVersion() != "1:2.0~rc1-3+b1" || residual.GetArchitecture() != "amd64" ||
		broken.GetArchitecture() != "i386" {
		t.Fatalf("raw native fields changed: %v / %v", residual, broken)
	}
	if residual.GetNativeId() != "libsample:amd64" || broken.GetNativeId() != "libsample:i386" ||
		batch.GetRecords()[0].GetId() == batch.GetRecords()[1].GetId() {
		t.Fatal("multiarch entries do not have distinct native identities")
	}
	if removed.GetState() != "not-installed" || removed.Version != nil || removed.Architecture != nil {
		t.Fatalf("absent native optional fields became invented values: %v", removed)
	}
	requireQualifiedPackages(t, batch.GetRecords(), scope)
	if batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() ||
		batch.GetMetadata().
			GetSource() !=
			"dpkg:configured-status-file" || batch.GetMetadata().GetNamespace() != scope {
		t.Fatalf("stable file evidence was misclassified: %v", batch.GetMetadata())
	}
	if !strings.Contains(strings.Join(batch.GetMetadata().GetLimitations(), " "), "other package providers") {
		t.Fatal("provider coverage limits disappeared")
	}
	again := collectFixture(t, p, nil)
	if again.GetRecords()[0].GetId() != batch.GetRecords()[0].GetId() ||
		!bytes.Equal(
			again.GetRecords()[0].GetInstalledPackage().GetProviderRevision(),
			residual.GetProviderRevision(),
		) {
		t.Fatal("unchanged database identity or weak revision was unstable")
	}
}

func TestDeb822ContinuationsAndExplicitDescription(t *testing.T) {
	t.Parallel()
	content := "Package: folded-package\r\nStatus: hold ok\r\n installed\r\nArchitecture: arm64\r\nVersion: 2:1.0~rc1-1\r\nDescription: Summary\r\n Long detail\r\n .\r\n  preformatted\r\n\tTabbed\r\n"
	p, _ := fixtureProbe(t, content)
	request := &v1.Request{Probe: "packages", Fields: []string{"installed_package.description", "version"}}
	before := proto.CloneOf(request)
	batch := collectFixture(t, p, request)
	native := batch.GetRecords()[0].GetInstalledPackage()
	if native.GetDescription() != "Summary\nLong detail\n\n preformatted\nTabbed" || native.Description == nil {
		t.Fatalf("formatted description was not decoded: %q", native.GetDescription())
	}
	if native.GetState() != "installed" || native.GetDesiredState() != "hold" || native.GetVersion() != "2:1.0~rc1-1" {
		t.Fatalf("folded native fields changed: %v", native)
	}
	if !proto.Equal(request, before) {
		t.Fatal("collector mutated its request")
	}
}

func TestDescriptionIsNotBufferedWithoutSelection(t *testing.T) {
	t.Parallel()
	content := "Package: description-package\nStatus: install ok installed\nDescription: summary\n" + strings.Repeat(
		" "+strings.Repeat("x", 4096)+"\n",
		32,
	)
	p, path := fixtureProbe(t, content)
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	records, stats, err := packages.DecodeDatabaseForTest(t.Context(), file, "system", false)
	if err != nil {
		t.Fatal(err)
	}
	if stats.DescriptionCapacity != 0 || stats.DescriptionTruncated ||
		records[0].GetInstalledPackage().Description != nil {
		t.Fatal("unselected description was buffered, truncated, or emitted")
	}
	batch := collectFixture(t, p, &v1.Request{Fields: []string{"description"}})
	if !batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() ||
		len(batch.GetRecords()[0].GetInstalledPackage().GetDescription()) != maxDescriptionBytes {
		t.Fatalf("bounded enrichment incorrectly changed membership proof: %v", batch.GetMetadata())
	}
}

func TestDescriptionTruncationKeepsUTF8Prefix(t *testing.T) {
	t.Parallel()
	prefix := strings.Repeat("x", maxDescriptionBytes-1)
	p, _ := fixtureProbe(
		t,
		"Package: utf8-description\nStatus: install ok installed\nDescription: "+prefix+"€tail\n following text\n",
	)
	batch := collectFixture(t, p, &v1.Request{Fields: []string{"description"}})
	description := batch.GetRecords()[0].GetInstalledPackage().GetDescription()
	if description != prefix || !utf8.ValidString(description) || !batch.GetMetadata().GetPartial() {
		t.Fatalf(
			"truncation skipped bytes or split UTF-8: length=%d, valid=%t",
			len(description),
			utf8.ValidString(description),
		)
	}
}

func TestMalformedAndOversizeDiskStateFailsExplicitly(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, content string
		code          v1.Code
	}{
		{"empty", "", v1.Code_DATA_GAP},
		{"whitespace", "\n\n", v1.Code_DATA_GAP},
		{"truncated", "Package: missing-status\n", v1.Code_DATA_GAP},
		{"orphan-continuation", " continuation\n", v1.Code_DATA_GAP},
		{"bad-header", "Package missing-colon\nStatus: install ok installed\n", v1.Code_DATA_GAP},
		{"duplicate-field", "Package: duplicate\npAcKaGe: duplicate\nStatus: install ok installed\n", v1.Code_DATA_GAP},
		{"duplicate-unknown-field", "Package: duplicate\nStatus: install ok installed\nX-Field: one\nx-field: two\n", v1.Code_DATA_GAP},
		{"duplicate-identity", "Package: duplicate\nStatus: install ok installed\nArchitecture: amd64\n\nPackage: duplicate\nStatus: deinstall ok config-files\nArchitecture: amd64\n", v1.Code_DATA_GAP},
		{"missing-status-component", "Package: malformed\nStatus: install installed\n", v1.Code_DATA_GAP},
		{"extra-status-component", "Package: malformed\nStatus: install ok installed extra\n", v1.Code_DATA_GAP},
		{"invalid-desired", "Package: malformed\nStatus: surprise ok installed\n", v1.Code_DATA_GAP},
		{"invalid-error", "Package: malformed\nStatus: install bad installed\n", v1.Code_DATA_GAP},
		{"invalid-state", "Package: malformed\nStatus: install ok healthy\n", v1.Code_DATA_GAP},
		{"invalid-package", "Package: contains:separator\nStatus: install ok installed\n", v1.Code_DATA_GAP},
		{"invalid-architecture", "Package: malformed\nStatus: install ok installed\nArchitecture: bad/arch\n", v1.Code_DATA_GAP},
		{"empty-version", "Package: malformed\nStatus: install ok installed\nVersion: \n", v1.Code_DATA_GAP},
		{"invalid-utf8", "Package: malformed\nStatus: install ok installed\nDescription: \xff\n", v1.Code_DATA_GAP},
		{"control-byte", "Package: malformed\nStatus: install ok installed\nX-Field: a\x00b\n", v1.Code_DATA_GAP},
		{"oversize-state", "Package: oversized\nStatus: " + strings.Repeat("x", maxStatusBytes+1) + "\n", v1.Code_RESOURCE_EXHAUSTED},
		{"oversize-line", "Package: oversized\nStatus: install ok installed\nX-Field: " + strings.Repeat("x", maxLineBytes) + "\n", v1.Code_RESOURCE_EXHAUSTED},
		{"oversize-field", "Package: oversized\nStatus: install ok installed\nX-Field: start\n" + strings.Repeat(" "+strings.Repeat("x", 4096)+"\n", maxFieldBytes/4096+1), v1.Code_RESOURCE_EXHAUSTED},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			p, _ := fixtureProbe(t, test.content)
			batch, err := p.Collect(t.Context(), nil)
			requireCode(t, err, test.code)
			if batch != nil {
				t.Fatal("invalid database produced a publishable snapshot")
			}
		})
	}
}

func TestInputAndFieldCountBoundsUseRealFiles(t *testing.T) {
	t.Parallel()
	t.Run("input", func(t *testing.T) {
		t.Parallel()
		p, path := fixtureProbe(t, "")
		file, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		truncateErr := file.Truncate(maxInputBytes + 1)
		closeErr := file.Close()
		if truncateErr != nil || closeErr != nil {
			t.Fatalf("fixture creation failed: %v / %v", truncateErr, closeErr)
		}
		_, err = p.Collect(t.Context(), nil)
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	})
	t.Run("fields", func(t *testing.T) {
		t.Parallel()
		var content strings.Builder
		content.WriteString("Package: many-fields\nStatus: install ok installed\n")
		for index := range maxFields {
			fmt.Fprintf(&content, "X-Field-%d: value\n", index)
		}
		p, _ := fixtureProbe(t, content.String())
		_, err := p.Collect(t.Context(), nil)
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	})
	t.Run("paragraph", func(t *testing.T) {
		t.Parallel()
		var content strings.Builder
		content.WriteString("Package: large-paragraph\nStatus: install ok installed\n")
		for field := range 3 {
			fmt.Fprintf(&content, "X-Field-%d: value\n", field)
			content.WriteString(strings.Repeat(" "+strings.Repeat("x", 4096)+"\n", 200))
		}
		p, _ := fixtureProbe(t, content.String())
		_, err := p.Collect(t.Context(), nil)
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	})
}

func TestEncodedInventoryOutputIsBounded(t *testing.T) {
	t.Parallel()
	var content strings.Builder
	description := strings.Repeat("x", maxDescriptionBytes)
	for index := range 520 {
		fmt.Fprintf(
			&content,
			"Package: bounded-%d\nStatus: install ok installed\nDescription: %s\n\n",
			index,
			description,
		)
	}
	p, _ := fixtureProbe(t, content.String())
	batch, err := p.Collect(t.Context(), &v1.Request{Fields: []string{"description"}})
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if batch != nil {
		t.Fatal("over-budget output became a publishable snapshot")
	}
	withoutDescription := collectFixture(t, p, nil)
	if len(withoutDescription.GetRecords()) != 520 || proto.Size(withoutDescription) >= 8<<20 {
		t.Fatal("omitted enrichment did not preserve a bounded inventory")
	}
}

func TestUnsupportedSelectorsFailBeforeReadingDatabase(t *testing.T) {
	t.Parallel()
	p := packages.New(packages.Options{DatabasePath: filepath.Join(t.TempDir(), "missing")})
	for _, request := range []*v1.Request{
		{Probe: "services"},
		{Operation: v1.Operation_EXECUTE},
		{Operation: v1.Operation_HISTORY},
		{Fields: []string{"environment"}},
		{Fields: []string{"database_path"}},
		{Filter: &v1.Filter{Pid: 1}},
		{Filter: &v1.Filter{Port: 80}},
		{Filter: &v1.Filter{Protocol: "tcp"}},
		{Filter: &v1.Filter{Address: "/tmp/status"}},
		{Filter: &v1.Filter{State: "installed"}},
		{Filter: &v1.Filter{Namespace: "system"}},
		{Action: &v1.Action{}},
		{Filesystem: &v1.FilesystemRequest{}},
		{ServiceControl: &v1.ServiceControlRequest{}},
	} {
		_, err := p.Collect(t.Context(), request)
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
	unknown := &v1.Filter{}
	unknown.ProtoReflect().SetUnknown([]byte{0x38, 0x01})
	_, err := p.Collect(t.Context(), &v1.Request{Filter: unknown})
	requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	valid, _ := fixtureProbe(t, nativeFixture)
	batch := collectFixture(t, valid, &v1.Request{Filter: &v1.Filter{}})
	if len(batch.GetRecords()) != 3 {
		t.Fatal("empty filter changed native enumeration")
	}
}

func TestMissingNonregularAndDeniedDatabasesAreNotEmptySuccess(t *testing.T) {
	t.Parallel()
	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		p := packages.New(packages.Options{DatabasePath: filepath.Join(t.TempDir(), "missing")})
		_, err := p.Collect(t.Context(), nil)
		requireCode(t, err, v1.Code_NOT_FOUND)
		if p.Capability(t.Context()).GetStatus() == v1.CapabilityStatus_AVAILABLE {
			t.Fatal("missing explicit database claimed availability")
		}
	})
	t.Run("directory", func(t *testing.T) {
		t.Parallel()
		p := packages.New(packages.Options{DatabasePath: t.TempDir()})
		_, err := p.Collect(t.Context(), nil)
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	})
	t.Run("symlink", func(t *testing.T) {
		t.Parallel()
		_, target := fixtureProbe(t, nativeFixture)
		link := filepath.Join(t.TempDir(), "status-link")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("native symlink fixture unavailable: %v", err)
		}
		_, err := packages.New(packages.Options{DatabasePath: link}).Collect(t.Context(), nil)
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	})
	t.Run("denied", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("mode-bit denial requires a non-root POSIX caller")
		}
		p, path := fixtureProbe(t, nativeFixture)
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Chmod(path, 0600); err != nil {
				t.Error(err)
			}
		})
		_, err := p.Collect(t.Context(), nil)
		requireCode(t, err, v1.Code_PERMISSION_DENIED)
		if p.Capability(t.Context()).GetStatus() != v1.CapabilityStatus_CAP_PERMISSION_DENIED {
			t.Fatal("denied database capability did not expose native denial")
		}
	})
}

func TestCancellationAndAdmissionAreBounded(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, nativeFixture)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := p.Collect(ctx, nil)
	requireCode(t, err, v1.Code_CANCELLED)
	release, admissionErr := packages.HoldAdmissionForTest(t.Context(), p)
	if admissionErr != nil {
		t.Fatal(admissionErr)
	}
	defer release()
	ctx, cancel = context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	_, err = p.Collect(ctx, nil)
	requireCode(t, err, v1.Code_DEADLINE_EXCEEDED)
}

func TestDefaultProviderIsExplicitlyUnsupportedOffNativePlatforms(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		t.Skip("Live default providers are exercised by the integration owner")
	}
	p := packages.New(packages.Options{})
	_, err := p.Collect(t.Context(), nil)
	requireCode(t, err, v1.Code_UNSUPPORTED)
	if p.Capability(t.Context()).GetStatus() != v1.CapabilityStatus_UNSUPPORTED_OS {
		t.Fatal("unsupported platform claimed a package provider")
	}
}
