package homebrewexec_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func nativeQueryJSON(t *testing.T, formulae, casks []map[string]any) []byte {
	t.Helper()
	if formulae == nil {
		formulae = []map[string]any{}
	}
	if casks == nil {
		casks = []map[string]any{}
	}
	data, err := json.Marshal(map[string]any{"formulae": formulae, "casks": casks})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func nativeInstalledFormula(name, fullName, tap string, versions ...string) map[string]any {
	kegs := make([]map[string]any, 0, len(versions))
	for _, version := range versions {
		kegs = append(kegs, map[string]any{"version": version, "used_options": []string{}})
	}
	return map[string]any{
		"name": name, "full_name": fullName, "tap": tap, "installed": kegs,
		"versions": map[string]any{"stable": "999.0", "head": "HEAD"},
		"revision": 7, "version_scheme": 2, "oldnames": []string{}, "aliases": []string{},
		"pinned": false, "disabled": false,
	}
}

func nativeOutdatedItem(name, current string, versions ...string) map[string]any {
	return map[string]any{
		"name": name, "installed_versions": versions, "current_version": current, "pinned": false,
	}
}

func TestNativeQueryPreservesKegsAndUsesOnlyOutdatedCandidate(t *testing.T) {
	t.Parallel()
	installed := nativeQueryJSON(t, []map[string]any{
		nativeInstalledFormula("sample", "sample", "homebrew/core", "1.2.3_4", "2.0"),
		nativeInstalledFormula("current", "current", "homebrew/core", "4.0"),
	}, nil)
	outdated := nativeQueryJSON(t, []map[string]any{
		nativeOutdatedItem("sample", "10.0_1", "1.2.3_4"),
	}, nil)
	entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(), installed, outdated)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("lost native installation membership: %+v", entries)
	}
	sample := entries[0]
	if !slices.Equal(sample.InstalledVersions, []string{"1.2.3_4", "2.0"}) ||
		sample.CurrentVersion != "10.0_1" || !sample.Outdated || !sample.UpgradeEligible ||
		sample.Head || !sample.HeadKnown || sample.Pinned || !sample.PinnedKnown {
		t.Fatalf("native source semantics changed: %+v", sample)
	}
	if entries[1].Outdated || entries[1].CurrentVersion != "" || entries[1].UpgradeEligible {
		t.Fatalf("definition version became an update candidate: %+v", entries[1])
	}
}

func TestNativeQueryKeepsCasksReadOnlyAndJoinsTheirShortToken(t *testing.T) {
	t.Parallel()
	installed := nativeQueryJSON(t, nil, []map[string]any{{
		"token": "sample", "full_token": "vendor/tools/sample", "tap": "vendor/tools",
		"installed": "2,3", "version": "latest", "auto_updates": true,
	}})
	outdated := nativeQueryJSON(t, nil, []map[string]any{nativeOutdatedItem("sample", "4,5", "2,3")})
	entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(), installed, outdated)
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.FullName != "vendor/tools/sample" || entry.CurrentVersion != "4,5" ||
		!slices.Equal(entry.InstalledVersions, []string{"2,3"}) || !entry.Outdated ||
		entry.UpgradeEligible || entry.IneligibleReason == "" || entry.HeadKnown {
		t.Fatalf("cask evidence became formula authority: %+v", entry)
	}
}

func TestNativeQueryPreservesMissingFlagsAndCandidate(t *testing.T) {
	t.Parallel()
	formula := nativeInstalledFormula("sample", "sample", "homebrew/core", "1.0")
	delete(formula, "pinned")
	formula["PINNED"] = false
	candidate := nativeOutdatedItem("sample", "2.0", "1.0")
	candidate["pinned"], candidate["current_version"] = nil, nil
	entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(),
		nativeQueryJSON(t, []map[string]any{formula}, nil),
		nativeQueryJSON(t, []map[string]any{candidate}, nil))
	if err != nil {
		t.Fatal(err)
	}
	entry := entries[0]
	if entry.PinnedKnown || entry.Pinned || entry.CurrentVersion != "" ||
		!entry.Outdated || entry.UpgradeEligible || entry.IneligibleReason == "" {
		t.Fatalf("missing native flags became known false or an inferred candidate: %+v", entry)
	}
}

func TestNativeQueryEligibilityExclusions(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(map[string]any, map[string]any)
	}{
		{"pinned", func(formula, candidate map[string]any) {
			formula["pinned"], candidate["pinned"] = true, true
		}},
		{"head keg", func(formula, candidate map[string]any) {
			formula["installed"] = []map[string]any{{"version": "HEAD-abc_1", "used_options": []string{}}}
			candidate["installed_versions"] = []string{"HEAD-abc_1"}
		}},
		{"head keg revision", func(formula, candidate map[string]any) {
			formula["installed"] = []map[string]any{{"version": "HEAD_2", "used_options": []string{}}}
			candidate["installed_versions"] = []string{"HEAD_2"}
		}},
		{"head candidate", func(_ map[string]any, candidate map[string]any) {
			candidate["current_version"] = "HEAD"
		}},
		{"disabled", func(formula, _ map[string]any) { formula["disabled"] = true }},
		{"missing disabled", func(formula, _ map[string]any) { delete(formula, "disabled") }},
		{"missing rename evidence", func(formula, _ map[string]any) { delete(formula, "oldnames") }},
		{"rename", func(formula, _ map[string]any) { formula["oldnames"] = []string{"old-sample"} }},
		{"installed options", func(formula, _ map[string]any) {
			formula["installed"] = []map[string]any{{"version": "1.0", "used_options": []string{"--with-extra"}}}
		}},
		{"missing installed options", func(formula, _ map[string]any) {
			formula["installed"] = []map[string]any{{"version": "1.0"}}
		}},
		{"missing candidate", func(_ map[string]any, candidate map[string]any) {
			delete(candidate, "current_version")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			formula := nativeInstalledFormula("sample", "sample", "homebrew/core", "1.0")
			candidate := nativeOutdatedItem("sample", "2.0", "1.0")
			test.change(formula, candidate)
			entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(),
				nativeQueryJSON(t, []map[string]any{formula}, nil),
				nativeQueryJSON(t, []map[string]any{candidate}, nil))
			if err != nil {
				t.Fatal(err)
			}
			if entries[0].UpgradeEligible || entries[0].IneligibleReason == "" {
				t.Fatalf("unsupported native formula became eligible: %+v", entries[0])
			}
		})
	}
}

func TestNativeQueryRejectsInexactOrContradictoryJoins(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(map[string]any, map[string]any)
	}{
		{"bare tap name", func(_ map[string]any, candidate map[string]any) { candidate["name"] = "sample" }},
		{"other tap", func(_ map[string]any, candidate map[string]any) { candidate["name"] = "other/tools/sample" }},
		{"alias", func(_ map[string]any, candidate map[string]any) { candidate["name"] = "vendor/tools/alias" }},
		{"different keg", func(_ map[string]any, candidate map[string]any) {
			candidate["installed_versions"] = []string{"0.9"}
		}},
		{"duplicate keg", func(_ map[string]any, candidate map[string]any) {
			candidate["installed_versions"] = []string{"1.0", "1.0"}
		}},
		{"pin changed", func(_ map[string]any, candidate map[string]any) { candidate["pinned"] = true }},
		{"malformed pin", func(formula, _ map[string]any) { formula["pinned"] = "false" }},
		{"malformed candidate", func(_ map[string]any, candidate map[string]any) { candidate["current_version"] = 2 }},
		{"empty installed versions", func(_ map[string]any, candidate map[string]any) {
			candidate["installed_versions"] = []string{}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			formula := nativeInstalledFormula("sample", "vendor/tools/sample", "vendor/tools", "1.0")
			candidate := nativeOutdatedItem("vendor/tools/sample", "2.0", "1.0")
			test.change(formula, candidate)
			entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(),
				nativeQueryJSON(t, []map[string]any{formula}, nil),
				nativeQueryJSON(t, []map[string]any{candidate}, nil))
			if err == nil || entries != nil {
				t.Fatalf("inexact evidence returned an authoritative prefix: entries=%+v err=%v", entries, err)
			}
		})
	}
}

func TestNativeQueryRejectsDuplicateNativeRows(t *testing.T) {
	t.Parallel()
	formula := nativeInstalledFormula("sample", "sample", "homebrew/core", "1.0")
	candidate := nativeOutdatedItem("sample", "2.0", "1.0")
	for _, test := range []struct {
		name      string
		installed []map[string]any
		outdated  []map[string]any
	}{
		{"installed", []map[string]any{formula, formula}, []map[string]any{candidate}},
		{"outdated", []map[string]any{formula}, []map[string]any{candidate, candidate}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(),
				nativeQueryJSON(t, test.installed, nil), nativeQueryJSON(t, test.outdated, nil))
			if err == nil || entries != nil {
				t.Fatalf("duplicate evidence returned an authoritative prefix: %+v %v", entries, err)
			}
		})
	}
}

func TestNativeQueryRejectsUnsafeCanonicalTokens(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"", "--force", "-sample", "/tmp/sample.rb", "../sample", "vendor/../sample",
		"https://example.test/sample.rb", "vendor/tools/sample/extra", "sample --force", "Sample", "sample\nother"} {
		t.Run(token, func(t *testing.T) {
			t.Parallel()
			formula := nativeInstalledFormula(token, token, "homebrew/core", "1.0")
			entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(),
				nativeQueryJSON(t, []map[string]any{formula}, nil), nativeQueryJSON(t, nil, nil))
			if err == nil || entries != nil {
				t.Fatalf("unsafe target became native evidence: %+v %v", entries, err)
			}
		})
	}
}

func TestNativeJSONRejectsMalformedCompleteOutput(t *testing.T) {
	t.Parallel()
	for _, data := range []string{
		``, `null`, `[]`, `{}`, `{"formulae":[],"casks":null}`,
		`{"formulae":[],"casks":[],"extra":[]}`,
		`{"formulae":[],"formulae":[],"casks":[]}`,
		`{"formulae":[null],"casks":[]}`,
		`{"formulae":[{"pinned":false,"pinned":true}],"casks":[]}`,
		`{"formulae":[{"future":{"flag":false,"flag":true}}],"casks":[]}`,
		`{"formulae":[{"future":"\ud800"}],"casks":[]}`,
		`{"formulae":[],"casks":[]} {"extra":true}`,
		`{"formulae":[],"casks":[]}Warning: incomplete`,
		"{\"formulae\":[],\"casks\":[],\"bad\":\"\xff\"}",
	} {
		t.Run(data, func(t *testing.T) {
			t.Parallel()
			if err := homebrewexec.ValidateNativeJSONForTest(t.Context(), []byte(data)); err == nil {
				t.Fatalf("malformed or partial native JSON succeeded: %q", data)
			}
		})
	}
}

func TestNativeJSONRejectsStructuralBudgets(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, data string }{
		{"depth", `{"formulae":[{"future":` + strings.Repeat("[", homebrewexec.NativeJSONDepthForTest+1) +
			`0` + strings.Repeat("]", homebrewexec.NativeJSONDepthForTest+1) + `}],"casks":[]}`},
		{"string", `{"formulae":[{"future":"` +
			strings.Repeat("a", homebrewexec.NativeJSONStringBytesForTest+1) + `"}],"casks":[]}`},
		{"record", `{"formulae":[{"future":[` +
			strings.Repeat(" ", homebrewexec.NativeJSONRecordBytesForTest) + `]}],"casks":[]}`},
		{"records", `{"formulae":[` + strings.Repeat(`{},`, homebrewexec.NativeJSONRecordsForTest) +
			`{}],"casks":[]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := homebrewexec.ValidateNativeJSONForTest(t.Context(), []byte(test.data)); err == nil {
				t.Fatal("over-budget complete native output succeeded")
			}
		})
	}
}

func TestNativeQueryAcceptsOnlyProvenEmptyPrefix(t *testing.T) {
	t.Parallel()
	entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(),
		nativeQueryJSON(t, nil, nil), nativeQueryJSON(t, nil, nil))
	if err != nil || entries == nil || len(entries) != 0 {
		t.Fatalf("valid complete empty prefix failed: %+v %v", entries, err)
	}
}

func TestNativeDefinitionDigestBindsDefinitionNotInstalledState(t *testing.T) {
	t.Parallel()
	parse := func(formula map[string]any) homebrewexec.Entry {
		t.Helper()
		entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(),
			nativeQueryJSON(t, []map[string]any{formula}, nil), nativeQueryJSON(t, nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		return entries[0]
	}
	formula := nativeInstalledFormula("sample", "sample", "homebrew/core", "1.0")
	first := parse(formula)
	formula["installed"] = []map[string]any{{"version": "1.1", "used_options": []string{}, "time": 123}}
	second := parse(formula)
	if first.DefinitionDigest != second.DefinitionDigest {
		t.Fatal("installed receipt state became definition identity")
	}
	formula["future_definition"] = map[string]any{"script": "changed"}
	third := parse(formula)
	if first.DefinitionDigest == third.DefinitionDigest {
		t.Fatal("unknown native definition facts escaped selection binding")
	}
}

func TestNativeJSONRejectsCanceledEmptyCollection(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := homebrewexec.ValidateNativeJSONForTest(ctx, nativeQueryJSON(t, nil, nil))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled empty collection became authoritative: %v", err)
	}
}
