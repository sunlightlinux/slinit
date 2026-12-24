package dbusservice

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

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
	if _, err := ExportProps(conn, path, prop.Map{"t.T": {"P": {Value: "p"}}}); err != nil {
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
			want, got := answer(toPlain, path, call.method, call.args...), answer(toRouted, path, call.method, call.args...)
			if got != want {
				t.Errorf("%s on %s %v:\n got %q\nwant %q", call.method, path, call.args, got, want)
			}
		}
	}
}

// A call to a path with no object of its own must not reach godbus under
// that path, where it would walk the interfaces of the object above.
func TestUnknownPathsAreCalledAtTheRoot(t *testing.T) {
	server, _ := dbustest.Pair(t, CloseReceivedFDs()...)
	if err := exportHello(server, "/a", true); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[dbus.ObjectPath]dbus.ObjectPath{"/a": "/a", "/a/below": "/", "/b": "/", introspectPath: "/"} {
		msg := &dbus.Message{Type: dbus.TypeMethodCall, Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldPath:   dbus.MakeVariant(path),
			dbus.FieldMember: dbus.MakeVariant("Hello"),
		}}
		objectsOf(server).route(msg)
		if got := msg.Headers[dbus.FieldPath].Value(); got != want {
			t.Errorf("a call to %s goes to %v, want %s", path, got, want)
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

// Every export of the programs goes through Export and ExportProps: one
// that does not has its calls refused, and can run beside another.
func TestExportsAreLocked(t *testing.T) {
	direct := regexp.MustCompile(`\b(?:[cC]onn|bus|client|server)\.Export\w*\(|\bprop\.(?:Export|New)\(`)
	found := 0
	for _, dir := range []string{"../../cmd", "../../pkg", "../../internal"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				if code, _, _ := strings.Cut(line, "//"); direct.MatchString(code) {
					if filepath.Base(path) == "objects.go" && strings.HasSuffix(filepath.Dir(path), "dbusservice") {
						found++
						continue
					}
					t.Errorf("%s:%d: use dbusservice.Export: %s", path, i+1, strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found == 0 {
		t.Error("the pattern does not find objects.go's own exports")
	}
}
