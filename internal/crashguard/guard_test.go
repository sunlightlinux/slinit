package crashguard

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// bareAllowed lists the go statements and timer callbacks in packages
// linked into slinit that do not go through this package, each with the
// reason. Keys are "<file relative to the module>: <enclosing function>".
var bareAllowed = map[string]string{
	"internal/crashguard/crash.go: Go":        "the go statement every other one goes through",
	"internal/crashguard/crash.go: AfterFunc": "the time.AfterFunc every other one goes through",
	"pkg/shutdown/crashrecovery.go: startCrashDeadline": "the deadline of the crash path itself: a panic there must not lead back into the path it guards",
}

// A panic on a goroutine started by a bare go statement, or in the
// callback of a bare time.AfterFunc (which runs on a goroutine of its
// own), ends PID 1 with nothing recovering it: a kernel panic with no
// sync. Every one in a package linked into slinit goes through Go, GoN
// or AfterFunc, so that the crash path main installed takes it.
//
// Not covered, and not coverable from here: goroutines the standard
// library starts for itself (os/signal's loop, os/exec's copying
// goroutines and its Wait watchdog, the runtime's own). They run no code
// of this module. slinit links no third-party package that starts
// goroutines: golang.org/x/sys/unix is its only dependency outside the
// standard library, and the test fails should that change, so that the
// newcomer is looked at.
func TestNoBareGoroutines(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	const module = "github.com/sunlightlinux/slinit"
	seen := map[string]bool{}
	var thirdParty []string
	var walk func(dir string)
	walk = func(dir string) {
		if seen[dir] {
			return
		}
		seen[dir] = true
		pkg, err := build.Default.ImportDir(filepath.Join(root, dir), 0)
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		for _, imp := range pkg.Imports {
			switch {
			case imp == module || strings.HasPrefix(imp, module+"/"):
				walk(strings.TrimPrefix(strings.TrimPrefix(imp, module), "/"))
			case strings.Contains(strings.SplitN(imp, "/", 2)[0], "."):
				thirdParty = append(thirdParty, imp)
			}
		}
	}
	walk("cmd/slinit")
	if !seen["pkg/service"] || !seen["pkg/control"] || !seen["internal/crashguard"] {
		t.Fatalf("the walk from cmd/slinit missed packages it must reach: %v", seen)
	}
	for _, imp := range thirdParty {
		if imp != "golang.org/x/sys/unix" {
			t.Errorf("slinit now links %s: check what goroutines it starts, then name it here", imp)
		}
	}

	var findings []string
	used := map[string]bool{}
	fset := token.NewFileSet()
	for dir := range seen {
		// Every file, whatever its build constraints: a file built
		// only with a tag (paniconce, pprof) is PID 1's when it is.
		files, err := filepath.Glob(filepath.Join(root, dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			rel, _ := filepath.Rel(root, path)
			timeName := ""
			for _, im := range f.Imports {
				if im.Path.Value == `"time"` {
					timeName = "time"
					if im.Name != nil {
						timeName = im.Name.Name
					}
				}
			}
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				report := func(pos token.Pos, what string) {
					key := rel + ": " + fd.Name.Name
					if _, ok := bareAllowed[key]; ok {
						used[key] = true
						return
					}
					findings = append(findings, fmt.Sprintf("%s:%d: %s in %s",
						rel, fset.Position(pos).Line, what, fd.Name.Name))
				}
				ast.Inspect(fd, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.GoStmt:
						report(n.Pos(), "go statement")
					case *ast.SelectorExpr:
						if x, ok := n.X.(*ast.Ident); ok && timeName != "" && x.Name == timeName && n.Sel.Name == "AfterFunc" {
							report(n.Pos(), "time.AfterFunc")
						}
						if x, ok := n.X.(*ast.Ident); ok && x.Name == "context" && n.Sel.Name == "AfterFunc" {
							report(n.Pos(), "context.AfterFunc")
						}
					}
					return true
				})
			}
		}
	}
	sort.Strings(findings)
	for _, f := range findings {
		t.Errorf("%s: a panic there would end PID 1 without the crash path; use crashguard.Go, GoN or AfterFunc "+
			"(Serving as well if it serves one client), or add it to bareAllowed with the reason", f)
	}
	for key := range bareAllowed {
		if !used[key] {
			t.Errorf("bareAllowed has %q, which no longer exists: remove it", key)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("not at the module root: %v", err)
	}
}
