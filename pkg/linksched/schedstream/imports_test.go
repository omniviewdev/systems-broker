package schedstream_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const core = "github.com/omniviewdev/systems-broker/pkg/linksched"

// TestWrappersImportLittle: the wrappers import the standard library, the core, schedstream and,
// for the round trip of a socket, golang.org/x/sys/unix; none of them imports an SSH library, so
// a plugin that uses only HTTP links none.
func TestWrappersImportLittle(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{
		core: true, core + "/schedstream": true, core + "/internal/linkgate": true, "golang.org/x/sys/unix": true,
	}
	for _, dir := range []string{".", "../schedhttp", "../schedssh", "../internal/linkgate"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			name := e.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, perr := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.ImportsOnly)
			if perr != nil {
				t.Fatal(perr)
			}
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				first, _, _ := strings.Cut(p, "/")
				if strings.Contains(first, ".") && !allowed[p] {
					t.Errorf("%s/%s imports %s", dir, name, p)
				}
			}
		}
	}
}
