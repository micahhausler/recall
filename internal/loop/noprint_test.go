package loop

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
	"testing"
)

// The package never prints or exits; cmd/recall prints its events.
func TestNeverPrints(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	banned := map[string]bool{"os.Stdout": true, "os.Stderr": true, "os.Exit": true,
		"fmt.Print": true, "fmt.Printf": true, "fmt.Println": true}
	n := 0
	for _, f := range pkgs["loop"].Files {
		n++
		for _, imp := range f.Imports {
			if imp.Path.Value == `"log"` || imp.Path.Value == `"log/slog"` {
				t.Errorf("%s imports %s", fset.Position(imp.Pos()), imp.Path.Value)
			}
		}
		ast.Inspect(f, func(node ast.Node) bool {
			sel, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && banned[id.Name+"."+sel.Sel.Name] {
				t.Errorf("%s uses %s.%s", fset.Position(sel.Pos()), id.Name, sel.Sel.Name)
			}
			return true
		})
	}
	if n == 0 {
		t.Fatal("found no files")
	}
}
