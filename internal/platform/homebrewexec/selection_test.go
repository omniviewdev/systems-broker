package homebrewexec_test

import (
	"encoding/json"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func nativeSelectionFixture(t *testing.T) (*homebrewexec.Snapshot, *homebrewexec.Selection) {
	t.Helper()
	formula := nativeInstalledFormula("sample", "vendor/tools/sample", "vendor/tools", "1.0_2", "1.1")
	candidate := nativeOutdatedItem("vendor/tools/sample", "2.0", "1.0_2")
	entries, err := homebrewexec.ParseNativeQueryForTest(t.Context(),
		nativeQueryJSON(t, []map[string]any{formula}, nil),
		nativeQueryJSON(t, []map[string]any{candidate}, nil))
	if err != nil {
		t.Fatal(err)
	}
	identity := homebrewexec.Identity{
		ProviderID: "provider", Prefix: "/owned/prefix", CodeDigest: "code", ConfigDigest: "config",
	}
	entry := entries[0]
	return &homebrewexec.Snapshot{Identity: identity, Entries: entries}, &homebrewexec.Selection{
		Identity: identity, Name: entry.Name, FullName: entry.FullName, Kind: entry.Kind,
		CurrentVersion: entry.CurrentVersion, DefinitionDigest: entry.DefinitionDigest,
		InstalledVersions: slices.Clone(entry.InstalledVersions),
	}
}

func TestNativeSelectionMatchesOnlyExactBoundEvidence(t *testing.T) {
	t.Parallel()
	snapshot, selection := nativeSelectionFixture(t)
	entry, err := homebrewexec.MatchNativeSelectionForTest(snapshot, selection)
	if err != nil || entry.FullName != "vendor/tools/sample" || entry.Kind != "formula" {
		t.Fatalf("exact bound native selection failed: %+v %v", entry, err)
	}
}

func TestNativeSelectionRejectsStaleOrUnsupportedEvidence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*homebrewexec.Snapshot, *homebrewexec.Selection)
	}{
		{"other provider", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Identity.ProviderID = "other-provider"
		}},
		{"changed code", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Identity.CodeDigest = "new-code"
		}},
		{"changed config", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Identity.ConfigDigest = "new-config"
		}},
		{"missing formula", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries = nil
		}},
		{"changed name", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].Name = "renamed"
		}},
		{"changed canonical source", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].FullName = "other/tools/sample"
		}},
		{"changed candidate", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].CurrentVersion = "2.1"
		}},
		{"changed definition", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].DefinitionDigest = strings.Repeat("0", 64)
		}},
		{"changed keg", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].InstalledVersions[0] = "1.0_3"
		}},
		{"changed keg order", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			slices.Reverse(snapshot.Entries[0].InstalledVersions)
		}},
		{"not outdated", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].Outdated = false
		}},
		{"ineligible", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].UpgradeEligible = false
		}},
		{"pinned", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].Pinned = true
		}},
		{"pin unknown", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].PinnedKnown = false
		}},
		{"head", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].Head = true
		}},
		{"head unknown", func(snapshot *homebrewexec.Snapshot, _ *homebrewexec.Selection) {
			snapshot.Entries[0].HeadKnown = false
		}},
		{"alias selection", func(_ *homebrewexec.Snapshot, selection *homebrewexec.Selection) {
			selection.Name, selection.FullName = "alias", "vendor/tools/alias"
		}},
		{"bare selection", func(_ *homebrewexec.Snapshot, selection *homebrewexec.Selection) {
			selection.FullName = "sample"
		}},
		{"cask", func(_ *homebrewexec.Snapshot, selection *homebrewexec.Selection) { selection.Kind = "cask" }},
		{"empty target", func(_ *homebrewexec.Snapshot, selection *homebrewexec.Selection) {
			selection.FullName = ""
		}},
		{"option target", func(_ *homebrewexec.Snapshot, selection *homebrewexec.Selection) {
			selection.FullName = "--force"
		}},
		{"path target", func(_ *homebrewexec.Snapshot, selection *homebrewexec.Selection) {
			selection.FullName = "/tmp/sample.rb"
		}},
		{"url target", func(_ *homebrewexec.Snapshot, selection *homebrewexec.Selection) {
			selection.FullName = "https://example.test/sample.rb"
		}},
		{"invalid digest", func(_ *homebrewexec.Snapshot, selection *homebrewexec.Selection) {
			selection.DefinitionDigest = strings.Repeat("z", 64)
		}},
		{"no observed kegs", func(_ *homebrewexec.Snapshot, selection *homebrewexec.Selection) {
			selection.InstalledVersions = nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			snapshot, selection := nativeSelectionFixture(t)
			test.change(snapshot, selection)
			if _, err := homebrewexec.MatchNativeSelectionForTest(snapshot, selection); err == nil {
				t.Fatal("stale, ambiguous or unsupported native selection succeeded")
			}
		})
	}
}

func TestNativeSelectionRejectsNilInputs(t *testing.T) {
	t.Parallel()
	snapshot, selection := nativeSelectionFixture(t)
	if _, err := homebrewexec.MatchNativeSelectionForTest(snapshot, nil); err == nil {
		t.Fatal("nil selection succeeded")
	}
	if _, err := homebrewexec.MatchNativeSelectionForTest(nil, selection); err == nil {
		t.Fatal("nil snapshot succeeded")
	}
}

func nativeReceiptJSON(t *testing.T, path, tap, spec string, options []string) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"source": map[string]any{"path": path, "tap": tap, "spec": spec}, "used_options": options,
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestNativeReceiptRequiresExactCanonicalStableSource(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Homebrew runs only on macOS and Linux: its receipts name POSIX paths, " +
			"which are not absolute on Windows")
	}
	valid := nativeReceiptJSON(t, "/owned/tap/Formula/s/sample.rb", "vendor/tools", "stable", []string{})
	if reason := homebrewexec.ValidateNativeReceiptForTest(valid, "sample", "vendor/tools"); reason != "" {
		t.Fatalf("canonical stable receipt failed: %s", reason)
	}
	for _, test := range []struct{ name, path, tap, spec string }{
		{"alias target", "/owned/tap/Aliases/alias", "vendor/tools", "stable"},
		{"alias directory", "/owned/tap/Aliases/sample.rb", "vendor/tools", "stable"},
		{"different formula", "/owned/tap/Formula/other.rb", "vendor/tools", "stable"},
		{"relative source", "Formula/sample.rb", "vendor/tools", "stable"},
		{"unclean source", "/owned/tap/Formula/../Formula/sample.rb", "vendor/tools", "stable"},
		{"source missing", "", "vendor/tools", "stable"},
		{"source tap changed", "/owned/tap/Formula/sample.rb", "other/tools", "stable"},
		{"source tap absent", "/owned/tap/Formula/sample.rb", "", "stable"},
		{"head spec", "/owned/tap/Formula/sample.rb", "vendor/tools", "head"},
		{"missing spec", "/owned/tap/Formula/sample.rb", "vendor/tools", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			data := nativeReceiptJSON(t, test.path, test.tap, test.spec, []string{})
			if reason := homebrewexec.ValidateNativeReceiptForTest(data, "sample", "vendor/tools"); reason == "" {
				t.Fatal("ambiguous installed source was admitted")
			}
		})
	}
}

func TestNativeReceiptRejectsUnknownOptionsAndMalformedFacts(t *testing.T) {
	t.Parallel()
	for _, data := range [][]byte{
		nativeReceiptJSON(t, "/owned/tap/Formula/sample.rb", "vendor/tools", "stable", nil),
		nativeReceiptJSON(t, "/owned/tap/Formula/sample.rb", "vendor/tools", "stable", []string{"--with-extra"}),
		[]byte(`{"source":{},"used_options":[]}`),
		[]byte(`{"source":{},"source":{},"used_options":[]}`),
		[]byte(`{"source":{"spec":false},"used_options":[]}`),
		[]byte(`{"source":{},"used_options":"[]"}`),
	} {
		t.Run(string(data), func(t *testing.T) {
			t.Parallel()
			if reason := homebrewexec.ValidateNativeReceiptForTest(data, "sample", "vendor/tools"); reason == "" {
				t.Fatal("malformed or unavailable receipt facts succeeded")
			}
		})
	}
}

func TestNativeItemTrustReferenceUsesExactOriginEvidence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ remote, reference string }{
		{"https://github.com/Vendor/homebrew-tools.git", "vendor/tools"},
		{"git@github.com:vendor/homebrew-tools.git", "vendor/tools"},
		{"ssh://git@github.com/vendor/homebrew-tools.git/", "vendor/tools"},
		{"https://example.test/owned/tools.git", "https://example.test/owned/tools.git"},
		{"file:///owned/taps/tools", "file:///owned/taps/tools"},
		{"/owned/taps/tools", "/owned/taps/tools"},
		{"github.com/vendor/homebrew-tools.git", "github.com/vendor/homebrew-tools"},
		{"ssh://git@github.com:22/vendor/homebrew-tools.git", "ssh://git@github.com:22/vendor/homebrew-tools"},
	} {
		t.Run(test.remote, func(t *testing.T) {
			t.Parallel()
			config := []byte("[core]\n\tbare = false\n[remote \"origin\"]\n\turl = " + test.remote + "\n")
			reference, err := homebrewexec.NativeTapReferenceForTest(config, "vendor/tools")
			if err != nil || reference != test.reference {
				t.Fatalf("native trust reference changed: got=%q want=%q err=%v", reference, test.reference, err)
			}
		})
	}
}

func TestNativeItemTrustReferenceRejectsRemoteIndirection(t *testing.T) {
	t.Parallel()
	for _, config := range []string{
		`[remote "origin"]`,
		"[remote \"Origin\"]\nurl = https://github.com/vendor/homebrew-tools\n",
		"[remote \"origin\"]\nurl = https://github.com/vendor/homebrew-tools\nurl = file:///other\n",
		"[include]\npath = /other/config\n[remote \"origin\"]\nurl = file:///owned/tap\n",
		"[url \"file:///other\"]\ninsteadOf = https://github.com/\n[remote \"origin\"]\nurl = file:///owned/tap\n",
		"[extensions]\nworktreeConfig = true\n[remote \"origin\"]\nurl = file:///owned/tap\n",
		"[remote \"origin\"]\nurl = \"file:///owned/tap\"\n",
		"[remote \"origin\"]\nurl = file:///owned/tap # comment\n",
		"[ include ]\npath = /other/config\n[remote \"origin\"]\nurl = file:///owned/tap\n",
		"[url.file:///other]\ninsteadOf = https://github.com/\n[remote \"origin\"]\nurl = file:///owned/tap\n",
		"[core]\nvalue = continued\\\n[remote \"origin\"]\nurl = file:///owned/tap\n",
	} {
		t.Run(config, func(t *testing.T) {
			t.Parallel()
			if reference, err := homebrewexec.NativeTapReferenceForTest([]byte(config), "vendor/tools"); err == nil {
				t.Fatalf("unmodeled native origin succeeded: %q", reference)
			}
		})
	}
}

func TestNativeReceiptHeadPreservesSpecPresence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		spec  string
		known bool
		head  bool
	}{
		{"stable", true, false},
		{"head", true, true},
		{"", false, false},
	} {
		t.Run(test.spec, func(t *testing.T) {
			t.Parallel()
			raw := nativeReceiptJSON(t, "/owned/tap/Formula/sample.rb", "vendor/tools", test.spec, []string{})
			known, head := homebrewexec.NativeReceiptHeadForTest(raw, "sample", "vendor/tools")
			if known != test.known || head != test.head {
				t.Fatalf("receipt spec presence changed: known=%v head=%v", known, head)
			}
		})
	}
}
