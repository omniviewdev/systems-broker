package linksched_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

const corePath = "github.com/omniviewdev/systems-broker/pkg/linksched"

// forbidden returns the words that the core must not know: no plugin, no transport, no protocol.
func forbidden() []string {
	return []string{"proxmox", "ceph", "ssh", "http", "broker", "kubernetes"}
}

func coreFiles(t *testing.T) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, name, nil, 0)
		if perr != nil {
			t.Fatal(perr)
		}
		files[name] = f
	}
	if len(files) == 0 {
		t.Fatal("no files of the core found")
	}
	return fset, files
}

func TestCoreImportsOnlyTheStandardLibrary(t *testing.T) {
	t.Parallel()
	_, files := coreFiles(t)
	for name, f := range files {
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") {
				t.Errorf("%s imports %s: the core imports the standard library only", name, path)
			}
			if path == "net/http" || strings.HasPrefix(path, "net/http/") {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
}

func TestCoreKnowsNoPluginNoTransportNoProtocol(t *testing.T) {
	t.Parallel()
	fset, files := coreFiles(t)
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			var text string
			switch x := n.(type) {
			case *ast.Ident:
				text = x.Name
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					text = x.Value
				}
			default:
				return true
			}
			for _, word := range words(text) {
				if slices.Contains(forbidden(), word) {
					t.Errorf("%s: %q holds the word %q", fset.Position(n.Pos()), text, word)
				}
			}
			return true
		})
	}
	_ = files
}

// words splits an identifier or a string into lower-case words: at everything that is not a
// letter, where a lower-case letter is followed by an upper-case one, and at the end of a run of
// capitals. "ClassHealth" holds the words "class" and "health", not "ssh"; "HTTPServer" holds "http".
func words(text string) []string {
	rs := []rune(text)
	var out []string
	start := -1
	flush := func(end int) {
		if start >= 0 {
			out = append(out, strings.ToLower(string(rs[start:end])))
			start = -1
		}
	}
	for i, r := range rs {
		if !unicode.IsLetter(r) {
			flush(i)
			continue
		}
		if start < 0 {
			start = i
			continue
		}
		lowerThenUpper := unicode.IsUpper(r) && unicode.IsLower(rs[i-1])
		endOfCapitals := unicode.IsUpper(r) && unicode.IsUpper(rs[i-1]) && i+1 < len(rs) && unicode.IsLower(rs[i+1])
		if lowerThenUpper || endOfCapitals {
			flush(i)
			start = i
		}
	}
	flush(len(rs))
	return out
}

func TestWordsSplitsIdentifiersAndStrings(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"ClassHealth":    "class health",
		"HTTPServer":     "http server",
		"newSSHClient":   "new ssh client",
		"ceph-mon":       "ceph mon",
		"a Proxmox host": "a proxmox host",
	} {
		if got := strings.Join(words(in), " "); got != want {
			t.Errorf("words(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNoOtherPackageOfTheModuleImportsTheCore(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if strings.HasPrefix(filepath.ToSlash(rel), "pkg/linksched/") {
			return nil
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if perr != nil {
			return nil //nolint:nilerr // a file that does not parse is not ours to judge here
		}
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == corePath || strings.HasPrefix(p, corePath+"/") {
				t.Errorf("%s imports the scheduler: no other package of this module may", rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCoreImportsNoPackageOfTheModule(t *testing.T) {
	t.Parallel()
	_, files := coreFiles(t)
	for name, f := range files {
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); strings.HasPrefix(p, "github.com/omniviewdev/") {
				t.Errorf(
					"%s imports %s: the package must move to the plugin SDK by a change of the import path",
					name,
					p,
				)
			}
		}
	}
}
