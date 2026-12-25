package dbusservice

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

type hello struct{}

func (hello) Hello() (string, *dbus.Error) { return "hello", nil }

// exportHello puts an object with a method, a property and a description
// on path; with a nil v it takes it off again.
func exportHello(conn *dbus.Conn, path dbus.ObjectPath, on bool) error {
	if !on {
		for _, iface := range []string{"t.T", PropIface, introspectIface} {
			if err := Export(conn, nil, path, iface); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := ExportProps(conn, path, prop.Map{"t.T": {"P": {Value: "p"}}}, nil); err != nil {
		return err
	}
	if err := Export(conn, hello{}, path, "t.T"); err != nil {
		return err
	}
	return Export(conn, introspect.NewIntrospectable(&introspect.Node{Name: string(path),
		Interfaces: []introspect.Interface{{Name: "t.T", Methods: introspect.Methods(hello{})}}}),
		path, introspectIface)
}

// The answers are godbus's own, but for the order of the nodes, which
// there is that of a Go map and changes from call to call.
func TestRoutedAnswersAreGodbuss(t *testing.T) {
	routed, toRouted := dbustest.Pair(t, CloseReceivedFDs()...)
	plain, toPlain := dbustest.Pair(t)
	for _, c := range []*dbus.Conn{routed, plain} {
		for _, p := range []dbus.ObjectPath{"/a", "/a/b/c", "/a/b/d", "/a/bb", "/gone", "/z/y/x"} {
			if err := exportHello(c, p, true); err != nil {
				t.Fatal(err)
			}
		}
		if err := exportHello(c, "/gone", false); err != nil {
			t.Fatal(err)
		}
		if err := Export(c, hello{}, "/undescribed", "t.T"); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(c *dbus.Conn, path dbus.ObjectPath, method string, args ...any) string {
		call := c.Object("t.T", path).Call(method, 0, args...)
		if call.Err != nil {
			return "error: " + call.Err.Error()
		}
		if len(call.Body) == 1 {
			if s, ok := call.Body[0].(string); ok {
				if head, rest, ok := strings.Cut(s, "<node>\n"); ok && head == "" {
					lines := strings.Split(rest, "\n")
					sort.Strings(lines)
					return "<node>\n" + strings.Join(lines, "\n")
				}
				return s
			}
		}
		return strings.TrimSpace(strings.Join(strings.Fields(dbus.MakeVariant(call.Body).String()), " "))
	}
	if got := answer(toRouted, "/", introspectIface+".Introspect"); !strings.Contains(got, `"a"`) ||
		!strings.Contains(got, `"undescribed"`) || strings.Contains(got, "slinit") {
		t.Errorf("Introspect / = %q", got)
	}
	exported := map[dbus.ObjectPath]bool{"/a": true, "/a/b/c": true, "/a/b/d": true, "/a/bb": true, "/z/y/x": true, "/undescribed": true}
	for _, path := range []dbus.ObjectPath{"/", "/a", "/a/b", "/a/b/c", "/a/b/c/below", "/a/bb", "/gone",
		"/z", "/z/y/x", "/nothing/here", "/undescribed", "/undescribed/below", introspectPath, "/org"} {
		for _, call := range []struct {
			method string
			args   []any
		}{
			{introspectIface + ".Introspect", nil},
			{introspectIface + ".Introspect", []any{"an argument"}},
			{introspectIface + ".Introspect", []any{path}},
			{introspectIface + ".Other", nil},
			{"Introspect", nil}, // no interface, which D-Bus allows
			{"Hello", nil},
			{"t.T.Hello", nil},
			{"t.T.Hello", []any{"an argument"}},
			{"t.T.Nothing", nil},
			{"t.T.Introspect", nil},
			{PropIface + ".Get", []any{"t.T", "P"}},
			{PropIface + ".GetAll", []any{"t.T"}},
			{"org.freedesktop.DBus.ObjectManager.GetManagedObjects", nil},
			{"org.freedesktop.DBus.Peer.Ping", nil},
		} {
			if path == "/undescribed" && (call.method == "Introspect" ||
				strings.HasSuffix(call.method, ".Introspect") && call.args != nil) {
				continue // refused by both, in different words
			}
			if !exported[path] && call.method != "Introspect" && call.method != introspectIface+".Introspect" && !strings.Contains(call.method, ".Peer.") {
				err := toRouted.Object("t.T", path).Call(call.method, 0, call.args...).Err
				if e, ok := err.(dbus.Error); !ok || e.Name != "org.freedesktop.DBus.Error.UnknownObject" ||
					e.Error() != "Unknown object '"+string(path)+"'." {
					t.Errorf("%s on %s %v: %v, want UnknownObject", call.method, path, call.args, err)
				}
				continue
			}
			want, got := answer(toPlain, path, call.method, call.args...), answer(toRouted, path, call.method, call.args...)
			if got != want {
				t.Errorf("%s on %s %v:\n got %q\nwant %q", call.method, path, call.args, got, want)
			}
		}
	}
}

// A call to a path with no object of its own must not reach godbus under
// that path, where it would walk the interfaces of the object above.
func TestUnknownPathsAreNotLookedUp(t *testing.T) {
	server, _ := dbustest.Pair(t, CloseReceivedFDs()...)
	if err := exportHello(server, "/a", true); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[dbus.ObjectPath]dbus.ObjectPath{"/a": "/a", "/a/below": introspectPath, "/b": introspectPath, introspectPath: introspectPath} {
		msg := &dbus.Message{Type: dbus.TypeMethodCall, Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldPath:   dbus.MakeVariant(path),
			dbus.FieldMember: dbus.MakeVariant("Hello"),
		}}
		objectsOf(server).route(msg)
		if got := msg.Headers[dbus.FieldPath].Value(); got != want {
			t.Errorf("a call to %s goes to %v, want %s", path, got, want)
		}
		if got := msg.Headers[dbus.FieldMember].Value(); (got == noObject) != (want == introspectPath) {
			t.Errorf("a call to %s is one of %v", path, got)
		}
	}
}

// Objects come and go while clients ask about them, about the paths above
// and about paths below that do not exist. Run in a process of its own:
// the runtime ends one that it finds using a map from two sides at once.
func TestExportWhileAnswering(t *testing.T) {
	const env = "SLINIT_TEST_EXPORT_CHILD"
	if os.Getenv(env) == "" {
		cmd := exec.Command(os.Args[0], "-test.run", "^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), env+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			said := string(out)
			if m := regexp.MustCompile(`(?m)^(fatal error: .*|WARNING: DATA RACE)$`).FindString(said); m != "" {
				said = m
			}
			t.Fatalf("the process answering did not stay up: %v: %s", err, said)
		}
		return
	}
	server, client := dbustest.Pair(t, CloseReceivedFDs()...)
	stop := make(chan struct{})
	var asking, exporting sync.WaitGroup
	for _, c := range []struct {
		path   dbus.ObjectPath
		method string
	}{
		{"/", introspectIface + ".Introspect"},
		{"/a/1", introspectIface + ".Introspect"},
		{"/a/1/below", "t.T.Hello"},
		{"/b/1", "t.T.Hello"},
	} {
		asking.Add(1)
		go func() {
			defer asking.Done()
			for {
				select {
				case <-stop:
					return
				default:
					client.Object("t.T", c.path).Call(c.method, 0)
				}
			}
		}()
	}
	for _, top := range []string{"/a/", "/b/"} {
		exporting.Add(1)
		go func() {
			defer exporting.Done()
			for i := range 4000 {
				p := dbus.ObjectPath(top + strconv.Itoa(i%4))
				if err := exportHello(server, p, i/4%2 == 0); err != nil {
					t.Errorf("export %s: %v", p, err)
					return
				}
			}
		}()
	}
	exporting.Wait()
	close(stop)
	asking.Wait()
}

// An object with others below it stays as it is: see objects.
func TestExportRefusesToChangeAParent(t *testing.T) {
	server, client := dbustest.Pair(t, CloseReceivedFDs()...)
	for _, p := range []dbus.ObjectPath{"/a", "/a/b/c", "/ab"} {
		if err := exportHello(server, p, true); err != nil {
			t.Fatal(err)
		}
	}
	for what, err := range map[string]error{
		"one more interface":   Export(server, hello{}, "/a", "t.More"),
		"one less":             Export(server, nil, "/a", "t.T"),
		"an object in between": Export(server, hello{}, "/a/b", "t.T"),
		"an object at the top": Export(server, hello{}, "/", "t.T"),
	} {
		if err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	if _, err := ExportProps(server, "/a", prop.Map{"t.T": {"P": {Value: "q"}}}, nil); err == nil {
		t.Error("other properties were accepted")
	}
	if v, err := client.Object("t.T", "/a").GetProperty("t.T.P"); err != nil || v.Value() != "p" {
		t.Errorf("P = %v, %v after what was refused", v, err)
	}
	// Once there is nothing below, it may.
	if err := exportHello(server, "/a/b/c", false); err != nil {
		t.Fatal(err)
	}
	if err := exportHello(server, "/a", false); err != nil {
		t.Errorf("with nothing below: %v", err)
	}
}

type wrapped struct{ *prop.Properties }

func (wrapped) Get(string, string) (dbus.Variant, *dbus.Error) {
	return dbus.MakeVariant("wrapped"), nil
}

// The wrapper of ExportProps answers from the first call on.
func TestExportPropsWrapperIsThereFirst(t *testing.T) {
	server, client := dbustest.Pair(t, CloseReceivedFDs()...)
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := ExportProps(server, "/o", prop.Map{"t.T": {"P": {Value: "bare"}}}, func(p *prop.Properties) any {
			close(entered)
			<-release // the bare properties are exported by now
			return wrapped{p}
		})
		done <- err
	}()
	<-entered
	call := client.Object("t.T", "/o").Go(PropIface+".Get", 0, make(chan *dbus.Call, 1), "t.T", "P")
	select {
	case <-call.Done:
		t.Errorf("answered before the wrapper was there: %v, %v", call.Body, call.Err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if v, err := client.Object("t.T", "/o").GetProperty("t.T.P"); err != nil || v.Value() != "wrapped" {
		t.Errorf("Get = %v, %v", v, err)
	}
}

// directExports are the places in a Go source that export with godbus
// itself: a use of one of the Export methods of its Conn, told from others by
// the number of arguments (one more for a method expression), on whatever it
// is called; or of its prop package.
func directExports(fset *token.FileSet, file *ast.File) (at []token.Position) {
	args := map[string]int{}
	conn := reflect.TypeFor[*dbus.Conn]()
	for i := range conn.NumMethod() {
		m := conn.Method(i)
		if strings.HasPrefix(m.Name, "Export") {
			args[m.Name] = m.Type.NumIn() - 1
		}
	}
	own, props, godbus := "", "", false
	for _, i := range file.Imports {
		path, _ := strconv.Unquote(i.Path.Value)
		name := filepath.Base(path)
		if i.Name != nil {
			name = i.Name.Name
		}
		switch path {
		case "github.com/sunlightlinux/slinit/pkg/dbusservice":
			own = name
		case "github.com/godbus/dbus/v5/prop":
			props = name
		}
		godbus = godbus || strings.HasPrefix(path, "github.com/godbus/dbus/")
	}
	if !godbus && own == "" {
		return nil // no Conn to be had
	}
	called := map[ast.Expr]int{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			called[n.Fun] = len(n.Args)
		case *ast.SelectorExpr:
			on, _ := n.X.(*ast.Ident)
			if on != nil && on.Name == own && own != "" {
				return true
			}
			if on != nil && on.Name == props && props != "" {
				if n.Sel.Name == "Export" || n.Sel.Name == "New" {
					at = append(at, fset.Position(n.Pos()))
				}
				return true
			}
			want, ok := args[n.Sel.Name]
			if got, call := called[n]; ok && (!call || got == want || got == want+1) {
				at = append(at, fset.Position(n.Pos()))
			}
		}
		return true
	})
	return at
}

// Every export of the programs goes through Export and ExportProps: one
// that does not has its calls refused, and can run beside another.
func TestExportsAreLocked(t *testing.T) {
	// That it finds them, whatever they are called on.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", `package x
import (
	"github.com/godbus/dbus/v5"
	p "github.com/godbus/dbus/v5/prop"
	ds "github.com/sunlightlinux/slinit/pkg/dbusservice"
)
func f(x struct{ c *dbus.Conn }, get func() *dbus.Conn, s *ds.Service) {
	x.c.Export(nil, "/", "")
	get().ExportAll(nil, "/", "")
	e := x.c.ExportSubtree
	p.Export(x.c, "/", nil)
	(*dbus.Conn).Export(x.c, nil, "/", "")
	ds.Export(x.c, nil, "/", "")
	s.Export(nil)
}`, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, at := range directExports(fset, file) {
		lines = append(lines, at.Line)
	}
	if want := []int{8, 9, 10, 11, 12}; !slices.Equal(lines, want) {
		t.Errorf("exports found on the lines %v, want %v", lines, want)
	}

	found := 0
	for _, dir := range []string{"../../cmd", "../../pkg", "../../internal"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, at := range directExports(fset, file) {
				if filepath.Base(path) == "objects.go" && strings.HasSuffix(filepath.Dir(path), "dbusservice") {
					found++
					continue
				}
				t.Errorf("%s: use dbusservice.Export", at)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found != 3 {
		t.Errorf("%d exports found in objects.go, want its 3", found)
	}
}

// The names the D-Bus specification has, not godbus's own.
func TestPropError(t *testing.T) {
	other := dbus.NewError("t.T.Other", nil)
	for err, want := range map[*dbus.Error]string{
		prop.ErrIfaceNotFound: "org.freedesktop.DBus.Error.UnknownInterface",
		prop.ErrPropNotFound:  "org.freedesktop.DBus.Error.UnknownProperty",
		prop.ErrReadOnly:      "org.freedesktop.DBus.Error.PropertyReadOnly",
		prop.ErrInvalidArg:    "org.freedesktop.DBus.Error.InvalidArgs",
		other:                 "t.T.Other",
	} {
		if got := PropError(err, "t.T", "P"); got.Name != want {
			t.Errorf("%s: %s, want %s", err.Name, got.Name, want)
		}
	}
	if got := PropError(nil, "t.T", "P"); got != nil {
		t.Errorf("no error: %v", got)
	}
}
