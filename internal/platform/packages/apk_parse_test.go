package packages_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
)

const (
	apkTestScope  = "system:layer:0"
	apkTestDigest = "Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA="
)

func apkParagraph(name, version, fields string) string {
	return "C:" + apkTestDigest + "\nP:" + name + "\nV:" + version + "\n" + fields + "\n"
}

func decodeAPKFixture(t *testing.T, content string, description, metadata bool) []*v1.Record {
	t.Helper()
	records, readBytes, _, err := packages.DecodeAPKForTest(
		t.Context(), strings.NewReader(content), apkTestScope, description, metadata,
	)
	if err != nil {
		t.Fatal(err)
	}
	if readBytes != int64(len(content)) {
		t.Fatalf("reader lost input evidence: read %d, want %d", readBytes, len(content))
	}
	return records
}

func apkSourceFixture(t *testing.T, name string) string {
	t.Helper()
	content, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestAPKSourceDerivedInstalledLayouts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		fixture, name, version, architecture, description, broken string
		metadata                                                  *v1.PackageMetadata
	}{
		{
			fixture: "apk-v2-installed", name: "Lib_sample+native", version: "1.2.3_rc1-r7",
			architecture: "x86_64", description: "Native v2 sample", broken: "fsx",
			metadata: &v1.PackageMetadata{
				Homepage: new("https://example.invalid/v2"), SourceName: new("sample-source"),
				Maintainer:         new("Package Maintainer <maintainer@example.invalid>"),
				InstalledSizeBytes: new(uint64(4097)), License: new("MIT OR BSD-2-Clause"),
				BuildAtUnixSeconds: new(int64(1735689600)),
				SourceCommit:       new("0123456789abcdef0123456789abcdef01234567"),
				BrokenFiles:        new(true), BrokenScripts: new(true), BrokenXattrs: new(true),
			},
		},
		{
			fixture: "apk-v3-installed", name: "vendor-docs", version: "2.0_git20261101~abcdef-r12",
			architecture: "noarch", description: "Native v3 vendor metadata",
			metadata: &v1.PackageMetadata{
				Homepage: new("https://example.invalid/v3"), SourceName: new("vendor"),
				Maintainer:         new("Vendor Maintainer <maintainer@example.invalid>"),
				InstalledSizeBytes: new(uint64(8193)), License: new("BSD-3-Clause"),
				BuildAtUnixSeconds: new(int64(1793491200)),
				SourceCommit:       new("89abcdef0123456789abcdef0123456789abcdef"),
				BrokenFiles:        new(false), BrokenScripts: new(false), BrokenXattrs: new(false),
			},
		},
	} {
		t.Run(test.fixture, func(t *testing.T) {
			t.Parallel()
			records := decodeAPKFixture(t, apkSourceFixture(t, test.fixture), true, true)
			if len(records) != 1 {
				t.Fatalf("source-derived layout lost native package: %v", records)
			}
			native := records[0].GetInstalledPackage()
			if records[0].GetId() != "apk/"+apkTestScope+"/"+test.name ||
				native.GetProvider() != "apk" || native.GetScope() != apkTestScope ||
				native.GetNativeId() != test.name || native.GetName() != test.name || native.GetNativeKind() != "apk" ||
				native.GetVersion() != test.version || native.GetArchitecture() != test.architecture ||
				native.GetDescription() != test.description || native.GetState() != "installed" ||
				native.GetErrorState() != test.broken || native.GetDesiredState() != "" {
				t.Fatalf("native identity or installed evidence changed: %v", records[0])
			}
			if !proto.Equal(native.GetMetadata(), test.metadata) {
				t.Fatalf("native metadata or units changed: got %v, want %v", native.GetMetadata(), test.metadata)
			}
		})
	}
}

func TestAPKEnrichmentSelectionsStayIndependent(t *testing.T) {
	t.Parallel()
	content := apkSourceFixture(t, "apk-v2-installed")
	for _, test := range []struct {
		name                  string
		description, metadata bool
	}{
		{name: "base"},
		{name: "description", description: true},
		{name: "metadata", metadata: true},
		{name: "both", description: true, metadata: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			native := decodeAPKFixture(t, content, test.description, test.metadata)[0].GetInstalledPackage()
			if (native.Description != nil) != test.description || (native.GetMetadata() != nil) != test.metadata {
				t.Fatalf("independent optional fields were allocated or lost: %v", native)
			}
			if native.GetErrorState() != "fsx" || native.GetState() != "installed" {
				t.Fatalf("base inventory dropped native broken evidence: %v", native)
			}
		})
	}
}

func TestAPKAbsentEmptyAndZeroMetadataStayDistinct(t *testing.T) {
	t.Parallel()
	absent := decodeAPKFixture(t, apkParagraph("missing-data", "", ""), true, true)[0].GetInstalledPackage()
	requireAbsentAPKMetadata(t, absent)
	explicit := decodeAPKFixture(t, apkParagraph("zero-data", "", "A:\nI:0\nt:0\nU:\nL:\nT:\n"), true, true)[0].
		GetInstalledPackage()
	metadata := explicit.GetMetadata()
	if explicit.Version != nil || explicit.Architecture != nil || explicit.Description == nil ||
		explicit.GetDescription() != "" || metadata.InstalledSizeBytes == nil || metadata.GetInstalledSizeBytes() != 0 ||
		metadata.BuildAtUnixSeconds == nil || metadata.GetBuildAtUnixSeconds() != 0 ||
		metadata.Homepage == nil || metadata.GetHomepage() != "" || metadata.License == nil || metadata.GetLicense() != "" {
		t.Fatalf("recorded zero or empty native fields became absent: %v", explicit)
	}
	for _, native := range []*v1.InstalledPackage{absent, explicit} {
		broken := native.GetMetadata()
		if broken.BrokenFiles == nil || broken.GetBrokenFiles() ||
			broken.BrokenScripts == nil || broken.GetBrokenScripts() ||
			broken.BrokenXattrs == nil || broken.GetBrokenXattrs() {
			t.Fatalf("omitted native broken bits did not preserve their false state: %v", broken)
		}
	}
}

func requireAbsentAPKMetadata(t *testing.T, absent *v1.InstalledPackage) {
	t.Helper()
	if absent.Version != nil || absent.Architecture != nil || absent.Description != nil ||
		absent.GetMetadata().InstalledSizeBytes != nil || absent.GetMetadata().BuildAtUnixSeconds != nil ||
		absent.GetMetadata().Homepage != nil || absent.GetMetadata().License != nil ||
		absent.GetMetadata().SourceVersion != nil || absent.GetMetadata().InstalledOnRequest != nil ||
		absent.GetMetadata().InstalledAsDependency != nil || absent.GetMetadata().InstalledAtUnixSeconds != nil {
		t.Fatalf("unavailable APK evidence became a default or an install reason: %v", absent)
	}
}

func TestAPKBrokenFlagsDoNotTreatHashFeatureAsFailure(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		flags, broken          string
		files, scripts, xattrs bool
	}{
		{flags: ""},
		{flags: "f", broken: "f", files: true},
		{flags: "s", broken: "s", scripts: true},
		{flags: "x", broken: "x", xattrs: true},
		{flags: "xSs", broken: "xs", scripts: true, xattrs: true},
		{flags: "S"},
	} {
		t.Run("flags-"+test.flags, func(t *testing.T) {
			t.Parallel()
			native := decodeAPKFixture(t, apkParagraph("broken-state", "1-r0", "f:"+test.flags+"\n"), false, true)[0].
				GetInstalledPackage()
			metadata := native.GetMetadata()
			if native.GetState() != "installed" || native.GetErrorState() != test.broken ||
				metadata.GetBrokenFiles() != test.files || metadata.GetBrokenScripts() != test.scripts ||
				metadata.GetBrokenXattrs() != test.xattrs {
				t.Fatalf("native broken flags were flattened or confused with S: %v", native)
			}
		})
	}
}

func TestAPKInstallationIdentityDoesNotIncludeReleaseOrArchitecture(t *testing.T) {
	t.Parallel()
	before := decodeAPKFixture(t, apkParagraph("slot_1+native", "1.0-r1", "A:x86_64\n"), false, false)[0]
	after := decodeAPKFixture(t, apkParagraph("slot_1+native", "2.0-r9", "A:aarch64\n"), false, false)[0]
	if before.GetId() != after.GetId() || before.GetInstalledPackage().GetNativeId() != "slot_1+native" ||
		after.GetInstalledPackage().GetNativeId() != "slot_1+native" {
		t.Fatalf("release or architecture became a native installed slot: %v / %v", before, after)
	}
	_, _, _, err := packages.DecodeAPKForTest(t.Context(), strings.NewReader(
		apkParagraph("slot", "1-r0", "A:x86_64\n")+apkParagraph("slot", "2-r0", "A:aarch64\n"),
	), apkTestScope, false, false)
	requireCode(t, err, v1.Code_DATA_GAP)
}

func TestAPKRejectsMalformedOrTruncatedEvidence(t *testing.T) {
	t.Parallel()
	valid := apkParagraph("native", "1-r0", "")
	for _, test := range []struct {
		name, content string
	}{
		{name: "missing-line-feed", content: strings.TrimSuffix(valid, "\n\n")},
		{name: "missing-record-separator", content: strings.TrimSuffix(valid, "\n")},
		{name: "crlf-is-not-native-framing", content: strings.ReplaceAll(valid, "\n", "\r\n")},
		{name: "missing-name", content: "C:" + apkTestDigest + "\nV:1-r0\n\n"},
		{name: "missing-version-field", content: "C:" + apkTestDigest + "\nP:native\n\n"},
		{name: "missing-checksum-field", content: "P:native\nV:1-r0\n\n"},
		{name: "bad-name", content: apkParagraph("cmd:capability", "1-r0", "")},
		{name: "empty-name", content: apkParagraph("", "1-r0", "")},
		{name: "version-whitespace", content: apkParagraph("native", "1 r0", "")},
		{name: "architecture-whitespace", content: apkParagraph("native", "1-r0", "A:x86 64\n")},
		{name: "duplicate-scalar", content: apkParagraph("native", "1-r0", "T:one\nT:two\n")},
		{name: "duplicate-unselected-metadata", content: apkParagraph("native", "1-r0", "L:MIT\nL:BSD\n")},
		{name: "duplicate-state-flag", content: apkParagraph("native", "1-r0", "f:ff\n")},
		{name: "orphan-file", content: apkParagraph("native", "1-r0", "R:file\n")},
		{name: "orphan-file-hash", content: apkParagraph("native", "1-r0", "Z:"+apkTestDigest+"\n")},
		{name: "orphan-file-acl", content: apkParagraph("native", "1-r0", "a:0:0:644\n")},
		{name: "orphan-directory-acl", content: apkParagraph("native", "1-r0", "M:0:0:755\n")},
		{name: "empty-file-name", content: apkParagraph("native", "1-r0", "F:\nR:\n")},
		{name: "duplicate-file-acl", content: apkParagraph("native", "1-r0", "F:\nR:file\na:0:0:644\na:0:0:644\n")},
		{name: "bad-file-acl", content: apkParagraph("native", "1-r0", "F:\nM:0:0:888\n")},
		{name: "overflow-file-acl", content: apkParagraph("native", "1-r0", "F:\nM:4294967296:0:755\n")},
		{name: "truncated-digest", content: strings.Replace(valid, apkTestDigest, "Q1AAA", 1)},
		{name: "bad-base64-digest", content: strings.Replace(valid, apkTestDigest, "Q1!!!!!!!!!!!!!!!!!!!!!!!!!!!!", 1)},
		{name: "multibyte-key", content: apkParagraph("native", "1-r0", "é:value\n")},
		{name: "continuation", content: apkParagraph("native", "1-r0", " T:not-a-continuation\n")},
		{name: "invalid-utf8", content: apkParagraph("native", "1-r0", "T:\xff\n")},
		{name: "control-byte", content: apkParagraph("native", "1-r0", "T:bad\x00data\n")},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			records, _, _, err := packages.DecodeAPKForTest(
				t.Context(), strings.NewReader(test.content), apkTestScope, false, false,
			)
			requireCode(t, err, v1.Code_DATA_GAP)
			if records != nil {
				t.Fatal("malformed native evidence returned a replacement inventory")
			}
		})
	}
}

func TestAPKRejectsUnsupportedFormatsAndNativeExtensions(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, content string
	}{
		{name: "adb-installed-export", content: "ADB.\x69\x64\x62\x00\x00\x00\x00\x00"},
		{name: "compressed-archive", content: "\x1f\x8b\x08\x00"},
		{name: "unknown-required-field", content: apkParagraph("native", "1-r0", "Y:future\n")},
		{name: "unknown-lowercase-field", content: apkParagraph("native", "1-r0", "h:future\n")},
		{name: "unknown-state-bit", content: apkParagraph("native", "1-r0", "f:v\n")},
		{name: "unknown-checksum", content: "C:Q9unknown\nP:native\nV:1-r0\n\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			records, _, _, err := packages.DecodeAPKForTest(
				t.Context(), strings.NewReader(test.content), apkTestScope, false, false,
			)
			requireCode(t, err, v1.Code_UNSUPPORTED)
			if records != nil {
				t.Fatal("unsupported format or field was silently treated as installed inventory")
			}
		})
	}
}

func TestAPKSelectedNumericMetadataRejectsSignsAndOverflow(t *testing.T) {
	t.Parallel()
	for _, field := range []string{
		"I:-1", "I:+1", "I:", "I:1KiB", "I:18446744073709551616",
		"t:-1", "t:1.5", "t:", "t:9223372036854775808", "t:18446744073709551616",
	} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			content := apkParagraph("native", "1-r0", field+"\n")
			base := decodeAPKFixture(t, content, false, false)[0].GetInstalledPackage()
			if base.GetMetadata() != nil {
				t.Fatal("base inventory decoded unselected optional metadata")
			}
			records, _, _, err := packages.DecodeAPKForTest(
				t.Context(), strings.NewReader(content), apkTestScope, false, true,
			)
			requireCode(t, err, v1.Code_DATA_GAP)
			if records != nil {
				t.Fatal("invalid selected metadata returned native records")
			}
		})
	}
	maximum := decodeAPKFixture(t, apkParagraph("maximum", "1-r0",
		"I:18446744073709551615\nt:9223372036854775807\n"), false, true)[0].GetInstalledPackage().GetMetadata()
	if maximum.GetInstalledSizeBytes() != ^uint64(0) || maximum.GetBuildAtUnixSeconds() != int64(^uint64(0)>>1) {
		t.Fatalf("valid native integer limits were narrowed: %v", maximum)
	}
}

func TestAPKDescriptionBoundPreservesUTF8AndBaseCost(t *testing.T) {
	t.Parallel()
	description := strings.Repeat("a", maxDescriptionBytes-1) + "é-tail"
	content := apkParagraph("description", "1-r0", "T:"+description+"\n")
	base, _, baseStats, err := packages.DecodeAPKForTest(
		t.Context(), strings.NewReader(content), apkTestScope, false, false,
	)
	if err != nil || base[0].GetInstalledPackage().Description != nil || baseStats.DescriptionTruncated {
		t.Fatalf("base inventory retained description enrichment: %v / %v", baseStats, err)
	}
	enriched, _, stats, err := packages.DecodeAPKForTest(
		t.Context(), strings.NewReader(content), apkTestScope, true, false,
	)
	if err != nil {
		t.Fatal(err)
	}
	got := enriched[0].GetInstalledPackage().GetDescription()
	if !stats.DescriptionTruncated || len(got) != maxDescriptionBytes-1 || !utf8.ValidString(got) ||
		enriched[0].GetInstalledPackage().GetMetadata() != nil {
		t.Fatalf("description bound split UTF-8 or enabled metadata: length %d, stats %v", len(got), stats)
	}
}

func TestAPKFieldAndEncodedOutputBounds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, content string
		metadata      bool
	}{
		{name: "line", content: apkParagraph("native", "1-r0", "D:"+strings.Repeat("x", maxLineBytes)+"\n")},
		{name: "name", content: apkParagraph(strings.Repeat("n", 256), "1-r0", "")},
		{name: "version", content: apkParagraph("native", strings.Repeat("1", 4097), "")},
		{name: "architecture", content: apkParagraph("native", "1-r0", "A:"+strings.Repeat("x", 256)+"\n")},
		{name: "metadata", content: apkParagraph("native", "1-r0", "L:"+strings.Repeat("x", 4097)+"\n"), metadata: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, err := packages.DecodeAPKForTest(
				t.Context(), strings.NewReader(test.content), apkTestScope, false, test.metadata,
			)
			requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
		})
	}
	ignored := apkParagraph("native", "1-r0", "L:"+strings.Repeat("x", 4097)+"\n")
	if decodeAPKFixture(t, ignored, false, false)[0].GetInstalledPackage().GetMetadata() != nil {
		t.Fatal("unselected metadata grew base output")
	}
	var input strings.Builder
	description := "T:" + strings.Repeat("x", maxDescriptionBytes) + "\n"
	for index := range 1024 {
		input.WriteString(apkParagraph(fmt.Sprintf("output-%d", index), "1-r0", description))
	}
	records, _, stats, err := packages.DecodeAPKForTest(
		t.Context(),
		strings.NewReader(input.String()),
		"x",
		true,
		false,
	)
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if records != nil || stats.RecordCount == 0 || stats.RecordCount >= 1024 || stats.OutputBytes >= 8<<20 {
		t.Fatalf("encoded bound returned records or retained unbounded output: %v", stats)
	}
}

func TestAPKInputAndRecordCeilings(t *testing.T) {
	t.Parallel()
	header := "C:" + apkTestDigest + "\nP:large\nV:1-r0\n"
	padding := &apkRepeatingReader{
		text: "F:" + strings.Repeat("x", maxLineBytes-3) + "\n", remaining: maxInputBytes + 1,
	}
	records, readBytes, _, err := packages.DecodeAPKForTest(
		t.Context(), io.MultiReader(strings.NewReader(header), padding), "x", false, false,
	)
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if records != nil || readBytes > maxInputBytes+1 {
		t.Fatalf("input read exceeded its one-byte overflow witness: read %d", readBytes)
	}
	var input strings.Builder
	for index := range maxPackages + 1 {
		input.WriteString(apkParagraph(fmt.Sprintf("p%d", index), "1", ""))
	}
	records, _, stats, err := packages.DecodeAPKForTest(
		t.Context(), strings.NewReader(input.String()), "x", false, false,
	)
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if records != nil || stats.RecordCount != maxPackages {
		t.Fatalf("record ceiling was bypassed or shadowed by another bound: %v", stats)
	}
}

type apkRepeatingReader struct {
	text      string
	offset    int
	remaining int64
}

func (r *apkRepeatingReader) Read(buffer []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(buffer)) > r.remaining {
		buffer = buffer[:r.remaining]
	}
	written := 0
	for written < len(buffer) {
		n := copy(buffer[written:], r.text[r.offset:])
		written += n
		r.offset = (r.offset + n) % len(r.text)
	}
	r.remaining -= int64(written)
	return written, nil
}

func TestAPKCancellationStopsBeforeBufferedEvidenceIsPublished(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	records, readBytes, _, err := packages.DecodeAPKForTest(
		ctx, strings.NewReader(apkParagraph("native", "1-r0", "")), apkTestScope, false, false,
	)
	if !errors.Is(err, context.Canceled) || records != nil || readBytes != 0 {
		t.Fatalf("canceled reader published evidence or touched input: %v / %d", err, readBytes)
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	input := &apkCancelReader{input: strings.NewReader(apkParagraph("native", "1-r0", "")), cancel: cancel}
	records, _, _, err = packages.DecodeAPKForTest(ctx, input, apkTestScope, false, false)
	if !errors.Is(err, context.Canceled) || records != nil {
		t.Fatalf("cancellation after native read published buffered evidence: %v", err)
	}
}

type apkCancelReader struct {
	input  io.Reader
	cancel context.CancelFunc
}

func (r *apkCancelReader) Read(buffer []byte) (int, error) {
	n, err := r.input.Read(buffer)
	r.cancel()
	return n, err
}
