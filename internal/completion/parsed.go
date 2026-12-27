package completion

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var optionLiteral = regexp.MustCompile(`^(-[A-Za-z0-9]|--[a-z0-9][a-z0-9-]*)=?$`)

// CheckParsed is for a tool with a parser of its own, whose completion
// comes from its help: it fails for an option the Go files of dir compare
// an argument with (in a case, with ==, or as a prefix) that the
// completion does not offer, so an option left out of the help is
// noticed. unlisted are those left out on purpose.
func CheckParsed(t testing.TB, s Spec, dir string, unlisted ...string) {
	t.Helper()
	r, err := resolve(s)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := comparedOptions(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) == 0 {
		t.Fatalf("%s: no option comparisons found in %s", s.Name, dir)
	}
	for _, o := range parsed {
		if !r.hasOpt(o) && !slices.Contains(unlisted, o) {
			t.Errorf("%s: the parser takes %s, which its help, and so its completion, does not list", s.Name, o)
		}
	}
}

// comparedOptions are the option spellings dir's code compares with.
func comparedOptions(dir string) ([]string, error) {
	pkgs, err := parser.ParseDir(token.NewFileSet(), dir, func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		return nil, err
	}
	var out []string
	add := func(e ast.Expr) {
		l, ok := e.(*ast.BasicLit)
		if !ok || l.Kind != token.STRING {
			return
		}
		if v, _ := strconv.Unquote(l.Value); optionLiteral.MatchString(v) {
			out = append(out, strings.TrimSuffix(v, "="))
		}
	}
	for _, p := range pkgs {
		for _, file := range p.Files {
			ast.Inspect(file, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CaseClause:
					for _, e := range x.List {
						add(e)
					}
				case *ast.BinaryExpr:
					if x.Op == token.EQL {
						add(x.X)
						add(x.Y)
					}
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && len(x.Args) == 2 &&
						(sel.Sel.Name == "HasPrefix" || sel.Sel.Name == "CutPrefix") {
						add(x.Args[1])
					}
				}
				return true
			})
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
