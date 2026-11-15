package packages_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const metadataStringLimit = 4096

func TestDpkgMetadataOptInAndDescriptionIndependence(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, `Package: binary-package
Status: install ok installed
Architecture: arm64
Version: 1:2.0~rc1-3+b1
Source: source-package (1:2.0~rc1-3)
Homepage: https://example.test/project
Maintainer: Example Maintainer <maintainer@example.test>
Section: utils
Installed-Size: 2
Description: Native summary
`)
	ordinary := collectFixture(t, p, nil).GetRecords()[0]
	if ordinary.GetInstalledPackage().GetNativeKind() != "deb" ||
		ordinary.GetInstalledPackage().GetMetadata() != nil || ordinary.GetInstalledPackage().Description != nil {
		t.Fatalf("ordinary inventory allocated or emitted enrichment: %v", ordinary)
	}
	description := collectFixture(t, p, &v1.Request{Fields: []string{"description"}}).GetRecords()[0]
	if description.GetInstalledPackage().GetDescription() != "Native summary" ||
		description.GetInstalledPackage().GetMetadata() != nil {
		t.Fatalf("description selection also selected metadata: %v", description)
	}
	want := &v1.PackageMetadata{
		Homepage: new("https://example.test/project"), SourceName: new("source-package"),
		SourceVersion: new("1:2.0~rc1-3"), Maintainer: new("Example Maintainer <maintainer@example.test>"),
		Section: new("utils"), InstalledSizeBytes: new(uint64(2048)),
	}
	for _, fields := range [][]string{{"metadata"}, {"installed_package.metadata"}, {"metadata", "metadata", "native_kind"}} {
		batch := collectFixture(t, p, &v1.Request{Fields: fields})
		record := batch.GetRecords()[0]
		native := record.GetInstalledPackage()
		if !proto.Equal(native.GetMetadata(), want) || native.Description != nil ||
			native.GetVersion() != "1:2.0~rc1-3+b1" || record.GetId() != ordinary.GetId() ||
			!bytes.Equal(native.GetProviderRevision(), ordinary.GetInstalledPackage().GetProviderRevision()) ||
			batch.GetMetadata().GetPartial() {
			t.Fatalf("selected metadata changed native evidence or description presence: %v", batch)
		}
	}
	both := collectFixture(t, p, &v1.Request{Fields: []string{"description", "metadata"}}).GetRecords()[0]
	if both.GetInstalledPackage().Description == nil || !proto.Equal(both.GetInstalledPackage().GetMetadata(), want) {
		t.Fatalf("combined enrichment lost independent fields: %v", both)
	}
}

func TestDpkgMetadataAbsentSourceVersionAndZeroEstimate(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, `Package: absent-source
Status: install ok installed
Version: 2:9.0-1

Package: name-only-source
Status: install ok installed
Version: 2:9.0-1+b1
Source: native-source
Installed-Size: 0

Package: explicit-source
Status: install ok installed
Source: native-source	(2:9.0-1)
Installed-Size: 18014398509481983
`)
	records := collectFixture(t, p, &v1.Request{Fields: []string{"metadata"}}).GetRecords()
	if records[0].GetInstalledPackage().GetMetadata() != nil {
		t.Fatal("absent Source became an inferred binary name or version")
	}
	nameOnly := records[1].GetInstalledPackage().GetMetadata()
	if nameOnly.GetSourceName() != "native-source" || nameOnly.SourceVersion != nil ||
		nameOnly.InstalledSizeBytes == nil || nameOnly.GetInstalledSizeBytes() != 0 {
		t.Fatalf("absent source version or explicit zero size lost presence: %v", nameOnly)
	}
	explicit := records[2].GetInstalledPackage().GetMetadata()
	if explicit.GetSourceVersion() != "2:9.0-1" || explicit.GetInstalledSizeBytes() != 18446744073709550592 {
		t.Fatalf("native Source or largest safe KiB estimate changed: %v", explicit)
	}
}

func TestDpkgSelectedMetadataRejectsMalformedEvidence(t *testing.T) {
	t.Parallel()
	for _, evidence := range []string{
		"Source: source ()", "Source: source (1.0", "Source: source 1.0",
		"Source: source (1.0) extra", "Source: source ((1.0))", "Source: source (1.0 2)",
		"Source: (1.0)", "Source: Uppercase (1.0)", "Source: ",
		"Installed-Size: -1", "Installed-Size: 1.5", "Installed-Size: +1",
		"Installed-Size: 18446744073709551616", "Installed-Size: 18014398509481984",
		"Installed-Size: ",
	} {
		t.Run(evidence, func(t *testing.T) {
			t.Parallel()
			p, _ := fixtureProbe(t, "Package: sample\nStatus: install ok installed\n"+evidence+"\n")
			if ordinary := collectFixture(
				t,
				p,
				nil,
			); ordinary.GetRecords()[0].GetInstalledPackage().
				GetMetadata() !=
				nil {
				t.Fatal("unselected metadata affected ordinary inventory")
			}
			batch, err := p.Collect(t.Context(), &v1.Request{Fields: []string{"metadata"}})
			requireCode(t, err, v1.Code_DATA_GAP)
			if batch != nil {
				t.Fatalf("malformed selected native evidence became a publishable value: %v", batch)
			}
		})
	}
}

func TestDpkgMetadataUnknownAndDuplicateFields(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(
		t,
		"Package: sample\nStatus: install ok installed\nX-Future-Field: unknown\nSource: native-source\n",
	)
	batch := collectFixture(t, p, &v1.Request{Fields: []string{"installed_package.metadata"}})
	if batch.GetMetadata().GetPartial() ||
		batch.GetRecords()[0].GetInstalledPackage().GetMetadata().GetSourceName() != "native-source" {
		t.Fatalf("unknown native field changed selected evidence: %v", batch)
	}
	for _, content := range []string{
		"Source: one\nsOuRcE: two\n",
		"Homepage: https://one.test\nhomepage: https://two.test\n",
		"X-Future-Field: one\nx-future-field: two\n",
	} {
		duplicate, _ := fixtureProbe(t, "Package: sample\nStatus: install ok installed\n"+content)
		_, err := duplicate.Collect(t.Context(), &v1.Request{Fields: []string{"metadata"}})
		requireCode(t, err, v1.Code_DATA_GAP)
	}
	for _, field := range []string{"metadata.homepage", "installed_package.metadata.homepage", "unknown"} {
		_, err := p.Collect(t.Context(), &v1.Request{Fields: []string{field}})
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
	capability := p.Capability(t.Context())
	if capability.GetDescriptor_().GetVersion() != "2" ||
		!strings.Contains(capability.GetDescriptor_().GetSensitivity(), "installed_package.metadata") ||
		!strings.Contains(capability.GetDescriptor_().GetSensitivity(), "installed_package.description") {
		t.Fatalf("capability did not advertise additive selector contract: %v", capability)
	}
}

func TestDpkgSelectedMetadataStringAndTotalOutputBounds(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("x", metadataStringLimit)
	p, _ := fixtureProbe(t, "Package: sample\nStatus: install ok installed\nHomepage: "+text+"\n")
	if got := collectFixture(t, p, &v1.Request{Fields: []string{"metadata"}}).GetRecords()[0].GetInstalledPackage().
		GetMetadata().
		GetHomepage(); got != text {
		t.Fatal("metadata string at its bound was truncated")
	}
	oversized, _ := fixtureProbe(t, "Package: sample\nStatus: install ok installed\nHomepage: "+text+"x\n")
	_, err := oversized.Collect(t.Context(), &v1.Request{Fields: []string{"metadata"}})
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if len(collectFixture(t, oversized, nil).GetRecords()) != 1 {
		t.Fatal("unselected metadata applied the enrichment string bound")
	}
	var content strings.Builder
	for index := range 700 {
		fmt.Fprintf(
			&content,
			"Package: bounded-%d\nStatus: install ok installed\nHomepage: %s\nMaintainer: %s\nSection: %s\n\n",
			index,
			text,
			text,
			text,
		)
	}
	bounded, _ := fixtureProbe(t, content.String())
	batch, err := bounded.Collect(t.Context(), &v1.Request{Fields: []string{"metadata"}})
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if batch != nil || len(collectFixture(t, bounded, nil).GetRecords()) != 700 {
		t.Fatal("selected metadata escaped the shared encoded-output bound or changed default inventory")
	}
}
