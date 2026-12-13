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
	"internal/crashguard/crash.go: Go":                  "the go statement every other one goes through",
	"internal/crashguard/crash.go: AfterFunc":           "the time.AfterFunc every other one goes through",
	"pkg/shutdown/crashrecovery.go: startCrashDeadline": "the deadline of the crash path itself: a panic there must not lead back into the path it guards",
}

// A panic on a goroutine started by a bare go statement, or in the
// callback of a bare time.AfterFunc (which runs on a goroutine of its
// own), ends PID 1 with nothing recovering it: a kernel panic with no
// sync. Every one in a package linked into slinit goes through Go, GoN
// or AfterFunc, so that the crash path main installed takes it.
//
// The standard library starts goroutines of its own (os/signal's loop,
// os/exec's copying goroutines and its context watcher, the runtime's).
// Two of them run code of this module, and the test knows both shapes:
// the Cancel function of an exec.Cmd, and the Write method of a type of
// this module given to a command as Stdout or Stderr. Each must begin
// with `defer crashguard.Guard(name)`. The writer's type is read off
// the syntax (`&T{...}` or a variable declared so); one that arrives
// some other way is not seen.
//
// slinit links no third-party package that starts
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

	var findings, callbacks []string
	used := map[string]bool{}
	type writeMethod struct {
		file    string
		line    int
		guarded bool
	}
	writeMethods := map[string]writeMethod{} // "<dir>.<type>"
	execWriters := map[string]string{}       // "<dir>.<type>": where it is given to a command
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
			// Every declaration, not only functions: a function literal
			// in a package-level var (`var hook = func() { go ... }`)
			// is code like any other.
			for _, d := range f.Decls {
				where := "package level"
				switch d := d.(type) {
				case *ast.FuncDecl:
					where = d.Name.Name
					if d.Recv != nil && d.Name.Name == "Write" {
						writeMethods[dir+"."+recvName(d)] = writeMethod{rel, fset.Position(d.Pos()).Line, guardedFirst(d.Body)}
					}
				case *ast.GenDecl:
					for _, sp := range d.Specs {
						if vs, ok := sp.(*ast.ValueSpec); ok && len(vs.Names) > 0 {
							where = "var " + vs.Names[0].Name
							break
						}
					}
				}
				report := func(pos token.Pos, what string) {
					key := rel + ": " + where
					if _, ok := bareAllowed[key]; ok {
						used[key] = true
						return
					}
					findings = append(findings, fmt.Sprintf("%s:%d: %s in %s",
						rel, fset.Position(pos).Line, what, where))
				}
				ast.Inspect(d, func(n ast.Node) bool {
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
					case *ast.AssignStmt:
						// Code of this module that the standard library
						// runs on a goroutine of its own.
						for i, lhs := range n.Lhs {
							sel, ok := lhs.(*ast.SelectorExpr)
							if !ok || i >= len(n.Rhs) {
								continue
							}
							switch sel.Sel.Name {
							case "Cancel": // exec.Cmd.Cancel: os/exec's watchCtx goroutine
								if fl, ok := n.Rhs[i].(*ast.FuncLit); ok && !guardedFirst(fl.Body) {
									callbacks = append(callbacks, fmt.Sprintf("%s:%d: the Cancel function of a command in %s",
										rel, fset.Position(fl.Pos()).Line, where))
								}
							case "Stdout", "Stderr": // an io.Writer: os/exec's copying goroutine
								if tn := localTypeOf(n.Rhs[i]); tn != "" {
									execWriters[dir+"."+tn] = fmt.Sprintf("%s:%d", rel, fset.Position(n.Pos()).Line)
								}
							}
						}
					}
					return true
				})
			}
		}
	}
	for typ, at := range execWriters {
		m, ok := writeMethods[typ]
		if !ok {
			continue // a type without a Write of its own (it embeds one)
		}
		used["exec writer "+typ] = true
		if !m.guarded {
			callbacks = append(callbacks, fmt.Sprintf("%s:%d: the Write method of %s, which %s gives to a command as its output",
				m.file, m.line, typ, at))
		}
	}
	for _, typ := range []string{"pkg/control.tailBuffer", "pkg/service.cappedBuffer"} {
		if !used["exec writer "+typ] {
			t.Errorf("%s is no longer found as a writer given to a command: the test has lost sight of that shape", typ)
		}
	}
	sort.Strings(callbacks)
	for _, c := range callbacks {
		t.Errorf("%s: os/exec calls it on a goroutine of its own, where a panic ends PID 1 without the crash path; "+
			"its first statement must be `defer crashguard.Guard(\"<name>\")`", c)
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

// guardedFirst reports whether body's first statement is
// `defer crashguard.Guard(...)`.
func guardedFirst(body *ast.BlockStmt) bool {
	if body == nil || len(body.List) == 0 {
		return false
	}
	d, ok := body.List[0].(*ast.DeferStmt)
	if !ok {
		return false
	}
	sel, ok := d.Call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == "crashguard" && sel.Sel.Name == "Guard"
}

// recvName is the name of a method's receiver type.
func recvName(d *ast.FuncDecl) string {
	if len(d.Recv.List) == 0 {
		return ""
	}
	e := d.Recv.List[0].Type
	if s, ok := e.(*ast.StarExpr); ok {
		e = s.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// localTypeOf names the type of e when it can be read off the syntax
// and is one of e's own package: `&T{...}`, `T{...}`, or a variable
// declared from one of those or as `var v T`. Types of other packages
// (bytes.Buffer, *os.File) and everything it cannot read give "".
func localTypeOf(e ast.Expr) string {
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = u.X
	}
	switch e := e.(type) {
	case *ast.CompositeLit:
		if id, ok := e.Type.(*ast.Ident); ok {
			return id.Name
		}
	case *ast.Ident:
		if e.Obj == nil {
			return ""
		}
		switch decl := e.Obj.Decl.(type) {
		case *ast.AssignStmt:
			for i, lhs := range decl.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name == e.Name && i < len(decl.Rhs) {
					if _, again := decl.Rhs[i].(*ast.Ident); !again {
						return localTypeOf(decl.Rhs[i])
					}
				}
			}
		case *ast.ValueSpec:
			if id, ok := decl.Type.(*ast.Ident); ok {
				return id.Name
			}
			for i, name := range decl.Names {
				if name.Name == e.Name && i < len(decl.Values) {
					if _, again := decl.Values[i].(*ast.Ident); !again {
						return localTypeOf(decl.Values[i])
					}
				}
			}
		}
	}
	return ""
}
