//go:build darwin

package packages_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
)

const homebrewFormulaReceipt = `{"homebrew_version":"7.0.13","arch":"arm64","source":{"tap":"homebrew/core","versions":{"stable":"1.2.3"}}}`

func homebrewPrefix(t *testing.T) string {
	t.Helper()
	prefix, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return prefix
}

func writeHomebrewMetadata(t *testing.T, prefix, path, data string) string {
	t.Helper()
	absolute := filepath.Join(prefix, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absolute, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return absolute
}

func collectHomebrew(t *testing.T, description bool, prefixes ...string) *v1.Batch {
	t.Helper()
	batch, err := packages.CollectHomebrewForTest(t.Context(), prefixes, description)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func TestHomebrewFormulaKegsPreserveVersionsArchitectureAndPrefixIdentity(t *testing.T) {
	t.Parallel()
	first, second := homebrewPrefix(t), homebrewPrefix(t)
	writeHomebrewMetadata(t, first, "Cellar/sample@1/1.2.3_4/INSTALL_RECEIPT.json", homebrewFormulaReceipt)
	writeHomebrewMetadata(t, first, "Cellar/sample@1/HEAD-abc123_2/INSTALL_RECEIPT.json",
		`{"homebrew_version":"4.0.1","arch":"x86_64","source":{"tap":"vendor/tools"}}`)
	writeHomebrewMetadata(t, second, "Cellar/sample@1/1.2.3_4/INSTALL_RECEIPT.json",
		`{"homebrew_version":"4.0.1","source":{"tap":null}}`)
	batch := collectHomebrew(t, false, first, second)
	if len(batch.GetRecords()) != 3 || batch.GetMetadata().GetPartial() ||
		!batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("installed kegs or complete evidence lost: %v", batch)
	}
	if batch.GetMetadata().GetSource() != "darwin:homebrew-installed-metadata" {
		t.Fatalf("wrong native source: %v", batch.GetMetadata())
	}
	one := batch.GetRecords()[0].GetInstalledPackage()
	two := batch.GetRecords()[1].GetInstalledPackage()
	three := batch.GetRecords()[2].GetInstalledPackage()
	if one.GetVersion() != "1.2.3_4" || one.GetNativeId() != "formula/sample@1/1.2.3_4" ||
		one.GetArchitecture() != "arm64" || one.GetScope() != "prefix:"+first {
		t.Fatalf("first keg facts changed: %v", one)
	}
	if two.GetVersion() != "HEAD-abc123_2" || two.GetArchitecture() != "x86_64" ||
		two.GetName() != "vendor/tools/sample@1" {
		t.Fatalf("head revision, native architecture, or tap lost: %v", two)
	}
	if three.Architecture != nil || three.GetScope() != "prefix:"+second ||
		batch.GetRecords()[0].GetId() == batch.GetRecords()[2].GetId() {
		t.Fatalf("unknown architecture or prefix identity invented: %v", three)
	}
	for _, record := range batch.GetRecords() {
		native := record.GetInstalledPackage()
		if native.GetProvider() != "homebrew" || native.GetState() != "installed" ||
			native.GetDesiredState() != "" || native.GetErrorState() != "" || native.Description != nil ||
			len(native.GetProviderRevision()) != 32 {
			t.Fatalf("native state or optionality invented: %v", native)
		}
	}
	again := collectHomebrew(t, false, first, second)
	if !bytes.Equal(one.GetProviderRevision(), again.GetRecords()[0].GetInstalledPackage().GetProviderRevision()) {
		t.Fatal("stable weak revision changed without metadata changes")
	}
}

func TestHomebrewCaskMinimalJSONLegacyRubyAndFullInstalledJSON(t *testing.T) {
	t.Parallel()
	prefix := homebrewPrefix(t)
	writeHomebrewMetadata(
		t,
		prefix,
		"Caskroom/minimal/.metadata/3.29.0,build,a/20261112032549.366/Casks/minimal.json",
		`{}`,
	)
	writeHomebrewMetadata(t, prefix, "Caskroom/minimal/.metadata/INSTALL_RECEIPT.json",
		`{"homebrew_version":"7.0.13","arch":"arm64","source":{"version":"3.29.0,build,a","tap":"vendor/tap"}}`)
	sentinel := filepath.Join(prefix, "must-not-exist")
	writeHomebrewMetadata(t, prefix, "Caskroom/legacy/.metadata/latest/20220720233500.159/Casks/legacy.rb",
		`File.write("`+sentinel+`", "executed"); raise "must never run"`)
	writeHomebrewMetadata(
		t,
		prefix,
		"Caskroom/described/.metadata/1.0/20230506201408.000/Casks/described.json",
		`{"token":"described","full_token":"vendor/tools/described","version":"1.0","desc":"Installed app description"}`,
	)
	batch := collectHomebrew(t, true, prefix)
	if len(batch.GetRecords()) != 3 || batch.GetMetadata().GetPartial() ||
		!batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("minimal or legacy installed cask evidence rejected: %v", batch)
	}
	described := batch.GetRecords()[0].GetInstalledPackage()
	legacy := batch.GetRecords()[1].GetInstalledPackage()
	minimal := batch.GetRecords()[2].GetInstalledPackage()
	if described.GetDescription() != "Installed app description" || described.GetName() != "vendor/tools/described" {
		t.Fatalf("installed structured enrichment lost: %v", described)
	}
	if legacy.GetVersion() != "latest" || legacy.Architecture != nil || legacy.Description != nil {
		t.Fatalf("legacy unknown facts fabricated: %v", legacy)
	}
	if minimal.GetNativeId() != "cask/minimal" || minimal.GetName() != "vendor/tap/minimal" ||
		minimal.GetVersion() != "3.29.0,build,a" || minimal.GetArchitecture() != "arm64" {
		t.Fatalf("minimal cask identity or receipt facts lost: %v", minimal)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("inventory evaluated Ruby: %v", err)
	}
	withoutDescription := collectHomebrew(t, false, prefix)
	if withoutDescription.GetRecords()[0].GetInstalledPackage().Description != nil {
		t.Fatal("unselected description was emitted")
	}
}

func TestHomebrewCaskNewestTimestampDoesNotResurrectOlderInstallations(t *testing.T) {
	t.Parallel()
	prefix := homebrewPrefix(t)
	writeHomebrewMetadata(t, prefix, "Caskroom/downgraded/.metadata/9.0/20230101000000.000/Casks/downgraded.json", `{}`)
	writeHomebrewMetadata(t, prefix, "Caskroom/downgraded/.metadata/1.0/20240101000000.000/Casks/downgraded.json", `{}`)
	writeHomebrewMetadata(t, prefix, "Caskroom/damaged/.metadata/9.0/20230101000000.000/Casks/damaged.json", `{}`)
	if err := os.MkdirAll(
		filepath.Join(prefix, "Caskroom/damaged/.metadata/1.0/20240101000000.000"),
		0o700,
	); err != nil {
		t.Fatal(err)
	}
	// A Caskroom payload directory or receipt alone is not installed evidence.
	writeHomebrewMetadata(t, prefix, "Caskroom/residual/.metadata/INSTALL_RECEIPT.json",
		`{"homebrew_version":"7.0.13","source":{"version":"2.0"}}`)
	batch := collectHomebrew(t, false, prefix)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetInstalledPackage().GetNativeId() != "cask/downgraded" ||
		batch.GetRecords()[0].GetInstalledPackage().GetVersion() != "1.0" ||
		!batch.GetMetadata().GetPartial() || batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("newest timestamp selection asserted stale or residual installation: %v", batch)
	}
}

func TestHomebrewCaskMismatchedReceiptDoesNotInventInstallationFacts(t *testing.T) {
	t.Parallel()
	prefix := homebrewPrefix(t)
	writeHomebrewMetadata(t, prefix, "Caskroom/sample/.metadata/1.0/20240101000000.000/Casks/sample.json", `{}`)
	writeHomebrewMetadata(t, prefix, "Caskroom/sample/.metadata/INSTALL_RECEIPT.json",
		`{"homebrew_version":"7.0.13","arch":"arm64","source":{"version":"2.0","tap":"vendor/tap"}}`)
	batch := collectHomebrew(t, false, prefix)
	if len(batch.GetRecords()) != 1 {
		t.Fatalf("installed definition was lost: %v", batch)
	}
	native := batch.GetRecords()[0].GetInstalledPackage()
	if native.GetVersion() != "1.0" || native.GetName() != "sample" || native.Architecture != nil ||
		!batch.GetMetadata().GetPartial() || batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("another installation's receipt facts were attached: %v", batch)
	}
}

func TestHomebrewUnsafeReceiptsAndDirectoriesAreNotRead(t *testing.T) {
	t.Parallel()
	prefix, outside := homebrewPrefix(t), homebrewPrefix(t)
	writeHomebrewMetadata(t, prefix, "Cellar/good/1.0/INSTALL_RECEIPT.json", homebrewFormulaReceipt)
	external := writeHomebrewMetadata(t, outside, "INSTALL_RECEIPT.json", homebrewFormulaReceipt)
	for _, name := range []string{"linked", "pipe", "null", "corrupt"} {
		if err := os.MkdirAll(filepath.Join(prefix, "Cellar", name, "1.0"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(external, filepath.Join(prefix, "Cellar/linked/1.0/INSTALL_RECEIPT.json")); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(prefix, "Cellar/pipe/1.0/INSTALL_RECEIPT.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeHomebrewMetadata(t, prefix, "Cellar/null/1.0/INSTALL_RECEIPT.json", `null`)
	writeHomebrewMetadata(t, prefix, "Cellar/corrupt/1.0/INSTALL_RECEIPT.json", `{"homebrew_version":"7.0.13",`)
	if err := os.Symlink(filepath.Join(outside, "Cellar"), filepath.Join(prefix, "Cellar/escaped")); err != nil {
		t.Fatal(err)
	}
	writeHomebrewMetadata(t, prefix, "Caskroom/unsafe/.metadata/9.0/20230101000000.000/Casks/unsafe.json", `{}`)
	newer := filepath.Join(prefix, "Caskroom/unsafe/.metadata/1.0")
	if err := os.MkdirAll(newer, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(newer, "20240101000000.000")); err != nil {
		t.Fatal(err)
	}
	batch := collectHomebrew(t, false, prefix)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetInstalledPackage().GetName() != "good" ||
		!batch.GetMetadata().GetPartial() || batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("unsafe or corrupt evidence became installed records: %v", batch)
	}
}

func TestHomebrewMetadataBoundKeepsEarlierEvidencePartial(t *testing.T) {
	t.Parallel()
	prefix := homebrewPrefix(t)
	writeHomebrewMetadata(t, prefix, "Cellar/aaa/1.0/INSTALL_RECEIPT.json", homebrewFormulaReceipt)
	large := writeHomebrewMetadata(t, prefix, "Cellar/zzz/1.0/INSTALL_RECEIPT.json", "")
	if err := os.Truncate(large, 1<<20+1); err != nil {
		t.Fatal(err)
	}
	batch := collectHomebrew(t, false, prefix)
	if len(batch.GetRecords()) != 1 || len(batch.GetRecords()[0].GetInstalledPackage().GetProviderRevision()) != 32 ||
		!batch.GetMetadata().GetPartial() || batch.GetMetadata().GetEnumerationComplete() ||
		!strings.Contains(strings.Join(batch.GetMetadata().GetLimitations(), " "), "1 MiB") {
		t.Fatalf("metadata ceiling asserted a complete replacement or lost earlier evidence: %v", batch)
	}
}

func TestHomebrewDescriptionTruncationKeepsUTF8AndMembership(t *testing.T) {
	t.Parallel()
	prefix := homebrewPrefix(t)
	text := strings.Repeat("x", maxDescriptionBytes-1) + "€tail"
	writeHomebrewMetadata(t, prefix, "Caskroom/description/.metadata/1.0/20261112032549.366/Casks/description.json",
		`{"desc":"`+text+`"}`)
	batch := collectHomebrew(t, true, prefix)
	description := batch.GetRecords()[0].GetInstalledPackage().GetDescription()
	if description != text[:maxDescriptionBytes-1] || !utf8.ValidString(description) ||
		!batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("bounded cask enrichment damaged UTF-8 or membership: %v", batch)
	}
}

func TestHomebrewDiscoveryFindsNonstandardAndSymlinkedExecutablesWithoutExecution(t *testing.T) {
	t.Parallel()
	prefix, shimDirectory := homebrewPrefix(t), homebrewPrefix(t)
	sentinel := filepath.Join(prefix, "must-not-execute")
	executable := writeHomebrewMetadata(t, prefix, "bin/brew", "#!/bin/sh\ntouch '"+sentinel+"'\n")
	if err := os.Chmod(executable, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, filepath.Join(shimDirectory, "brew")); err != nil {
		t.Fatal(err)
	}
	prefixes, err := packages.DiscoverHomebrewPrefixesForTest(t.Context(), prefix,
		shimDirectory+string(os.PathListSeparator)+filepath.Join(prefix, "bin")+":.:relative")
	if err != nil {
		t.Fatal(err)
	}
	matches := 0
	for _, candidate := range prefixes {
		if candidate == prefix {
			matches++
		}
	}
	if !slices.Contains(prefixes, prefix) || matches != 1 {
		t.Fatalf("nonstandard prefix missing or duplicate canonical prefix: %v", prefixes)
	}
	for _, searchPath := range []string{shimDirectory, filepath.Join(prefix, "bin")} {
		discovered, discoverErr := packages.DiscoverHomebrewPrefixesForTest(t.Context(), "", searchPath)
		if discoverErr != nil || !slices.Contains(discovered, prefix) {
			t.Fatalf("PATH discovery missed a native prefix: prefixes=%v, error=%v", discovered, discoverErr)
		}
	}
	if _, statErr := os.Stat(sentinel); !os.IsNotExist(statErr) {
		t.Fatalf("discovery executed brew: %v", statErr)
	}
	_, err = packages.DiscoverHomebrewPrefixesForTest(t.Context(), "", strings.Repeat(shimDirectory+":", 129))
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
}

func TestHomebrewMissingProviderAndCancellationAreNative(t *testing.T) {
	t.Parallel()
	_, err := packages.CollectHomebrewForTest(t.Context(), []string{homebrewPrefix(t)}, false)
	requireCode(t, err, v1.Code_NOT_FOUND)
	if !strings.Contains(err.Error(), "Homebrew") || strings.Contains(err.Error(), "dpkg") ||
		!strings.Contains(err.Error(), "HOMEBREW_PREFIX") {
		t.Fatalf("missing provider lacks precise native remediation: %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = packages.CollectHomebrewForTest(canceled, []string{homebrewPrefix(t)}, false)
	requireCode(t, err, v1.Code_CANCELLED)
}

func TestHomebrewWeakRevisionTracksReceiptChangeWithRestoredMtime(t *testing.T) {
	t.Parallel()
	prefix := homebrewPrefix(t)
	path := writeHomebrewMetadata(t, prefix, "Cellar/sample/1.0/INSTALL_RECEIPT.json", homebrewFormulaReceipt)
	before := collectHomebrew(t, false, prefix)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	writeHomebrewMetadata(
		t,
		prefix,
		"Cellar/sample/1.0/INSTALL_RECEIPT.json",
		strings.Replace(homebrewFormulaReceipt, "arm64", "ppc64", 1),
	)
	if changeErr := os.Chtimes(path, time.Now(), info.ModTime()); changeErr != nil {
		t.Fatal(changeErr)
	}
	after := collectHomebrew(t, false, prefix)
	if bytes.Equal(
		before.GetRecords()[0].GetInstalledPackage().GetProviderRevision(),
		after.GetRecords()[0].GetInstalledPackage().GetProviderRevision(),
	) ||
		after.GetRecords()[0].GetInstalledPackage().GetArchitecture() != "ppc64" {
		t.Fatal("restored mtime hid a changed native receipt")
	}
}
