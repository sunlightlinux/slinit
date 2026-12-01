package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every binary imports pkg/config, slinitctl included, and slinitctl
// starts afresh for each command: what this package builds at init is
// paid on every slinitctl call, --version too. Between 4.0.6 and 4.12.0
// the systemd rule tables and their regexps, built at init, added
// ~0.25 ms and ~750 allocations to each call. They are built on the
// first unit read now (ensureSdRegistry, sync.OnceValue); the tests
// below keep it that way.

// sdRegistryEmptyAtStart is taken in TestMain, before any test runs:
// whatever package init filled is in the tables by then.
var sdRegistryEmptyAtStart bool

func TestMain(m *testing.M) {
	sdRegistryEmptyAtStart = len(sdServiceRules) == 0 && len(sdUnitRules) == 0 &&
		len(sdServiceNoEquivalent) == 0 && len(sdUnitNoEquivalent) == 0 &&
		len(sdServiceIgnored) == 0 && len(sdUnitIgnored) == 0 && len(sdFinishers) == 0
	// Tests read the tables directly; production code fills them from
	// applyUnitKey, applyServiceKey and finishSystemdUnit.
	ensureSdRegistry()
	os.Exit(m.Run())
}

func TestSystemdRegistryNotBuiltAtInit(t *testing.T) {
	if !sdRegistryEmptyAtStart {
		t.Fatal("the systemd rule tables were filled at package init; " +
			"register from a sdRegister* function called by ensureSdRegistry")
	}
}

// TestNoInitWork fails on a func init() or a package-level
// regexp.MustCompile in the package's non-test files. Either runs in
// every slinitctl call; build such things on first use instead
// (ensureSdRegistry, sync.OnceValue).
func TestNoInitWork(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.Name == "init" {
					t.Errorf("%s: func init() runs in every slinitctl call; "+
						"build its tables on first use (see ensureSdRegistry)", fset.Position(d.Pos()))
				}
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					for _, v := range spec.(*ast.ValueSpec).Values {
						call, ok := v.(*ast.CallExpr)
						if !ok {
							continue
						}
						sel, ok := call.Fun.(*ast.SelectorExpr)
						if !ok {
							continue
						}
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "regexp" &&
							strings.HasPrefix(sel.Sel.Name, "MustCompile") {
							t.Errorf("%s: a package-level regexp compiles in every slinitctl call; "+
								"wrap it in sync.OnceValue", fset.Position(call.Pos()))
						}
					}
				}
			}
		}
	}
}
