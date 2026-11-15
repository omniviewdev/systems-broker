//go:build darwin

package packages_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
)

func collectSelectedHomebrew(t *testing.T, description bool, prefix string) *v1.Batch {
	t.Helper()
	batch, err := packages.CollectHomebrewMetadataForTest(t.Context(), []string{prefix}, description)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func TestHomebrewSelectedReceiptPreservesFalseZeroAndNativeKegVersion(t *testing.T) {
	t.Parallel()
	prefix := homebrewPrefix(t)
	writeHomebrewMetadata(
		t,
		prefix,
		"Cellar/sample/1.2.3_4/INSTALL_RECEIPT.json",
		`{"homebrew_version":"7.0.13","installed_on_request":false,"installed_as_dependency":true,"time":0,"source":{"tap":"vendor/tools","versions":{"stable":"99.0"}},"future":{"values":[1,null,true]}}`,
	)
	writeHomebrewMetadata(
		t,
		prefix,
		"Cellar/unknown/2.0/INSTALL_RECEIPT.json",
		`{"homebrew_version":"4.0.1","installed_on_request":null,"installed_as_dependency":null,"time":null,"source":{"tap":null},"INSTALLED_ON_REQUEST":true}`,
	)
	ordinary := collectHomebrew(t, false, prefix)
	for _, record := range ordinary.GetRecords() {
		if record.GetInstalledPackage().GetMetadata() != nil ||
			record.GetInstalledPackage().GetNativeKind() != "formula" {
			t.Fatalf("ordinary inventory emitted metadata or lost native kind: %v", record)
		}
	}
	batch := collectSelectedHomebrew(t, false, prefix)
	if batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("valid native receipt evidence became partial: %v", batch)
	}
	native := batch.GetRecords()[0].GetInstalledPackage()
	metadata := native.GetMetadata()
	if native.GetVersion() != "1.2.3_4" || native.GetNativeId() != "formula/sample/1.2.3_4" ||
		metadata.InstalledOnRequest == nil || metadata.GetInstalledOnRequest() ||
		metadata.InstalledAsDependency == nil || !metadata.GetInstalledAsDependency() ||
		metadata.InstalledAtUnixSeconds == nil || metadata.GetInstalledAtUnixSeconds() != 0 ||
		metadata.GetPackageManagerVersion() != "7.0.13" || metadata.GetSourceTap() != "vendor/tools" ||
		metadata.Homepage != nil || metadata.SourceVersion != nil {
		t.Fatalf("receipt values were inferred, coerced, or lost presence: %v", native)
	}
	absent := batch.GetRecords()[1].GetInstalledPackage().GetMetadata()
	if absent.InstalledOnRequest != nil || absent.InstalledAsDependency != nil ||
		absent.InstalledAtUnixSeconds != nil || absent.SourceTap != nil {
		t.Fatalf("null or unknown fields became explicit native facts: %v", absent)
	}
}

func TestHomebrewSelectedReceiptRejectsMalformedBoolAndTime(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, extra string }{
		{"quoted bool", `"installed_on_request":"false"`},
		{"numeric bool", `"installed_as_dependency":0`},
		{"fractional time", `"time":123.5`},
		{"overflow time", `"time":9223372036854775808`},
		{"underflow time", `"time":-9223372036854775809`},
		{"quoted time", `"time":"0"`},
		{"fractional exponent", `"time":1e-3`},
		{"exponent bound", `"time":1e1000`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			prefix := homebrewPrefix(t)
			writeHomebrewMetadata(t, prefix, "Cellar/sample/1.0/INSTALL_RECEIPT.json",
				`{"homebrew_version":"7.0.13","source":{},`+test.extra+`}`)
			if ordinary := collectHomebrew(t, false, prefix); ordinary.GetMetadata().GetPartial() {
				t.Fatal("unselected receipt enrichment changed default inventory")
			}
			batch := collectSelectedHomebrew(t, false, prefix)
			metadata := batch.GetRecords()[0].GetInstalledPackage().GetMetadata()
			if metadata.InstalledOnRequest != nil || metadata.InstalledAsDependency != nil ||
				metadata.InstalledAtUnixSeconds != nil || metadata.GetPackageManagerVersion() != "7.0.13" ||
				!batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() {
				t.Fatalf("malformed optional evidence became a value or erased installation membership: %v", batch)
			}
		})
	}
}

func TestHomebrewSelectedReceiptPreservesInt64TimeWithoutFloatRounding(t *testing.T) {
	t.Parallel()
	for _, seconds := range []int64{-9223372036854775808, -1, 9007199254740993, 9223372036854775807} {
		t.Run(strconv.FormatInt(seconds, 10), func(t *testing.T) {
			t.Parallel()
			prefix := homebrewPrefix(t)
			writeHomebrewMetadata(t, prefix, "Cellar/sample/1.0/INSTALL_RECEIPT.json",
				fmt.Sprintf(`{"homebrew_version":"7.0.13","source":{},"time":%d}`, seconds))
			batch := collectSelectedHomebrew(t, false, prefix)
			metadata := batch.GetRecords()[0].GetInstalledPackage().GetMetadata()
			if metadata.InstalledAtUnixSeconds == nil || metadata.GetInstalledAtUnixSeconds() != seconds ||
				batch.GetMetadata().GetPartial() {
				t.Fatalf("integral native time changed or lost presence: %v", batch)
			}
		})
	}
}

func TestHomebrewSelectedReceiptAcceptsExactIntegralNumberNotation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		native  string
		seconds int64
	}{
		{"1.0", 1},
		{"1e3", 1000},
		{"9007199254740993.0", 9007199254740993},
		{"-9.223372036854775808e18", -9223372036854775808},
		{"0.000", 0},
	} {
		t.Run(test.native, func(t *testing.T) {
			t.Parallel()
			prefix := homebrewPrefix(t)
			writeHomebrewMetadata(t, prefix, "Cellar/sample/1.0/INSTALL_RECEIPT.json",
				`{"homebrew_version":"7.0.13","source":{},"time":`+test.native+`}`)
			batch := collectSelectedHomebrew(t, false, prefix)
			metadata := batch.GetRecords()[0].GetInstalledPackage().GetMetadata()
			if metadata.InstalledAtUnixSeconds == nil || metadata.GetInstalledAtUnixSeconds() != test.seconds ||
				batch.GetMetadata().GetPartial() {
				t.Fatalf("integral native number notation changed or rounded: %v", batch)
			}
		})
	}
}

func TestHomebrewSelectedCaskMetadataAndDescriptionStayIndependent(t *testing.T) {
	t.Parallel()
	prefix := homebrewPrefix(t)
	writeHomebrewMetadata(
		t,
		prefix,
		"Caskroom/sample/.metadata/1.0/20240101000000.000/Casks/sample.json",
		`{"token":"sample","version":"1.0","desc":"Native summary","homepage":"https://example.test/app","tap":"vendor/tools"}`,
	)
	ordinary := collectHomebrew(t, false, prefix).GetRecords()[0].GetInstalledPackage()
	if ordinary.GetMetadata() != nil || ordinary.Description != nil || ordinary.GetNativeKind() != "cask" {
		t.Fatalf("ordinary cask inventory emitted enrichment or lost kind: %v", ordinary)
	}
	description := collectHomebrew(t, true, prefix).GetRecords()[0].GetInstalledPackage()
	if description.GetDescription() != "Native summary" || description.GetMetadata() != nil {
		t.Fatalf("description also selected native metadata: %v", description)
	}
	selected := collectSelectedHomebrew(t, false, prefix).GetRecords()[0].GetInstalledPackage()
	if selected.Description != nil || selected.GetMetadata().GetHomepage() != "https://example.test/app" ||
		selected.GetMetadata().GetSourceTap() != "vendor/tools" || selected.GetMetadata().PackageManagerVersion != nil {
		t.Fatalf("structured installed cask metadata was inferred or entangled with description: %v", selected)
	}
	both := collectSelectedHomebrew(t, true, prefix).GetRecords()[0].GetInstalledPackage()
	if both.GetDescription() != "Native summary" || both.GetMetadata().GetHomepage() != "https://example.test/app" {
		t.Fatalf("combined cask selection lost a field: %v", both)
	}
}

func TestHomebrewContradictoryReceiptMetadataIsNotAttached(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, version, tap string }{
		{"tap conflict", "1.0", "vendor/receipt"},
		{"version conflict", "2.0", "vendor/installed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			prefix := homebrewPrefix(t)
			writeHomebrewMetadata(t, prefix, "Caskroom/sample/.metadata/1.0/20240101000000.000/Casks/sample.json",
				`{"homepage":"https://example.test/app","tap":"vendor/installed"}`)
			writeHomebrewMetadata(
				t,
				prefix,
				"Caskroom/sample/.metadata/INSTALL_RECEIPT.json",
				fmt.Sprintf(
					`{"homebrew_version":"7.0.13","installed_on_request":false,"time":0,"source":{"version":%q,"tap":%q}}`,
					test.version,
					test.tap,
				),
			)
			batch := collectSelectedHomebrew(t, false, prefix)
			native := batch.GetRecords()[0].GetInstalledPackage()
			metadata := native.GetMetadata()
			if native.GetVersion() != "1.0" || metadata.GetHomepage() != "https://example.test/app" ||
				!batch.GetMetadata().GetPartial() {
				t.Fatalf("contradiction erased independent installed evidence: %v", batch)
			}
			if test.version == "1.0" && (metadata.SourceTap != nil || metadata.InstalledOnRequest == nil ||
				batch.GetMetadata().GetEnumerationComplete() == false) {
				t.Fatalf("conflicting tap was chosen or unrelated receipt facts were lost: %v", batch)
			}
			if test.version != "1.0" && (metadata.PackageManagerVersion != nil || metadata.InstalledOnRequest != nil ||
				metadata.InstalledAtUnixSeconds != nil || metadata.GetSourceTap() != "vendor/installed" ||
				batch.GetMetadata().GetEnumerationComplete()) {
				t.Fatalf("another cask installation's receipt facts were attached: %v", batch)
			}
		})
	}
}

func TestHomebrewSelectedMetadataRejectsDuplicateFieldsAndBounds(t *testing.T) {
	t.Parallel()
	var manyFields strings.Builder
	for index := range 256 {
		fmt.Fprintf(&manyFields, `,"future%d":null`, index)
	}
	for _, evidence := range []string{
		`"time":0,"time":1`,
		`"future":1,"future":2`,
		`"source":{"tap":"vendor/first","tap":"vendor/second"}`,
		`"future":` + strings.Repeat("[", 33) + "0" + strings.Repeat("]", 33),
		`"` + strings.Repeat("x", 129) + `":null`,
		`"future":null` + manyFields.String(),
	} {
		prefix := homebrewPrefix(t)
		writeHomebrewMetadata(t, prefix, "Cellar/sample/1.0/INSTALL_RECEIPT.json",
			`{"homebrew_version":"7.0.13","source":{},`+evidence+`}`)
		batch := collectSelectedHomebrew(t, false, prefix)
		if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetInstalledPackage().GetMetadata() != nil ||
			!batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() {
			t.Fatalf("duplicate or over-budget selected JSON fabricated enrichment or membership: %v", batch)
		}
	}
}

func TestHomebrewSelectedMetadataStringsNeverTruncateOrCoerce(t *testing.T) {
	t.Parallel()
	for _, homepage := range []string{
		`123`, `""`, `"bad\u0000text"`, `"bad\ud800text"`, `"bad\udc00text"`,
		`"` + strings.Repeat("x", metadataStringLimit+1) + `"`,
	} {
		prefix := homebrewPrefix(t)
		writeHomebrewMetadata(t, prefix, "Caskroom/sample/.metadata/1.0/20240101000000.000/Casks/sample.json",
			`{"homepage":`+homepage+`}`)
		batch := collectSelectedHomebrew(t, false, prefix)
		metadata := batch.GetRecords()[0].GetInstalledPackage().GetMetadata()
		if metadata != nil && metadata.Homepage != nil ||
			!batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() {
			t.Fatalf("invalid selected string became fabricated or truncated text: %v", batch)
		}
	}
	prefix := homebrewPrefix(t)
	writeHomebrewMetadata(t, prefix, "Caskroom/sample/.metadata/1.0/20240101000000.000/Casks/sample.json",
		`{"homepage":"`+strings.Repeat("x", metadataStringLimit-4)+`\ud801\udc00"}`)
	batch := collectSelectedHomebrew(t, false, prefix)
	if got := batch.GetRecords()[0].GetInstalledPackage().
		GetMetadata().
		GetHomepage(); got != strings.Repeat("x", metadataStringLimit-4)+"𐐀" ||
		batch.GetMetadata().GetPartial() {
		t.Fatal("valid surrogate pair or string at the metadata bound changed")
	}
}
