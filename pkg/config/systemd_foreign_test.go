package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A timer, path or socket of another name that is for the service, loaded
// by the daemon's loader and converted: what systemd does once the trigger
// unit is enabled.
func TestForeignTriggerStartsTheService(t *testing.T) {
	t.Skip("not done: slinit does not know whether a trigger unit is enabled, and one of another name may be shipped disabled (systemd_links.go)")
	for _, c := range []struct {
		file, text string
		carried    func(*ServiceDescription) bool
	}{
		{"nightly.timer", "[Timer]\nOnCalendar=daily\nUnit=foo.service\n",
			func(d *ServiceDescription) bool { return d.StartOnCalendar != "" }},
		{"watch.path", "[Path]\nPathExists=/x\nUnit=foo.service\n",
			func(d *ServiceDescription) bool { return len(d.StartOnPaths) > 0 }},
		{"ctl.socket", "[Socket]\nListenStream=/run/c\nService=foo.service\n",
			func(d *ServiceDescription) bool { return slices.Contains(d.SocketPaths, "/run/c") }},
	} {
		t.Run(c.file, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, c.file, c.text)
			converted, _ := sockConvert(t, dir, sockSvc)
			dl := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), nil)
			dl.SetSystemdDirs([]string{dir})
			loaded, _, err := dl.Description("foo")
			if err != nil {
				t.Fatal(err)
			}
			if !c.carried(loaded) || !c.carried(converted) {
				t.Errorf("%s is not carried to foo: loaded %v, converted %v", c.file, c.carried(loaded), c.carried(converted))
			}
		})
	}
}

// What the warning tells the user to do makes the trigger work, and ends
// the warning.
func TestForeignTriggerAdviceWorks(t *testing.T) {
	const timer = "[Timer]\nOnCalendar=daily\nUnit=foo.service\n"
	const path = "[Path]\nPathExists=/x\nUnit=foo.service\n"
	const socket = "[Socket]\nListenStream=/run/c\nService=foo.service\n"
	const own = "[Socket]\nListenStream=/run/own\n"
	for _, c := range []struct {
		name   string
		units  map[string]string
		advice string
		link   [2]string // made as advised
		svc    string    // the service as advised
		works  func(*ServiceDescription) bool
	}{
		{"timer", map[string]string{"nightly.timer": timer}, "link it as foo.timer in a unit directory",
			[2]string{"nightly.timer", "foo.timer"}, sockSvc,
			func(d *ServiceDescription) bool { return d.StartOnCalendar == "daily" }},
		{"path", map[string]string{"watch.path": path}, "link it as foo.path in a unit directory",
			[2]string{"watch.path", "foo.path"}, sockSvc,
			func(d *ServiceDescription) bool { return len(d.StartOnPaths) == 1 }},
		{"socket", map[string]string{"ctl.socket": socket}, "name it in a Sockets= line of the service",
			[2]string{}, sockSvc + "Sockets=ctl.socket\n",
			func(d *ServiceDescription) bool { return slices.Equal(d.SocketPaths, []string{"/run/c"}) }},
		{"socket beside its own", map[string]string{"ctl.socket": socket, "foo.socket": own},
			"name it in a Sockets= line of the service, with foo.socket",
			[2]string{}, sockSvc + "Sockets=ctl.socket foo.socket\n",
			func(d *ServiceDescription) bool { return slices.Equal(d.SocketPaths, []string{"/run/c", "/run/own"}) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for n, text := range c.units {
				writeUnit(t, dir, n, text)
			}
			desc, warns := sockConvert(t, dir, sockSvc)
			if c.works(desc) || !sockWarnedEnd(warns, c.advice) {
				t.Fatalf("before: works %v, warnings %q", c.works(desc), warns)
			}
			if c.link[0] != "" {
				if err := os.Symlink(c.link[0], filepath.Join(dir, c.link[1])); err != nil {
					t.Fatal(err)
				}
			}
			desc, warns = sockConvert(t, dir, c.svc)
			if !c.works(desc) || sockWarned(warns, "this service (") {
				t.Errorf("as advised: works %v, warnings %q", c.works(desc), warns)
			}
		})
	}

	// With a timer of its own the link has no place: a drop-in has.
	dir := t.TempDir()
	writeUnit(t, dir, "nightly.timer", timer)
	writeUnit(t, dir, "foo.timer", "[Timer]\nOnCalendar=weekly\n")
	if _, warns := sockConvert(t, dir, sockSvc); !sockWarnedEnd(warns, "add its settings to foo.timer in a foo.timer.d/*.conf") {
		t.Errorf("beside foo.timer: %q", warns)
	}
}

func sockWarnedEnd(warns []SystemdWarning, end string) bool {
	return slices.ContainsFunc(warns, func(w SystemdWarning) bool { return strings.HasSuffix(w.Msg, end) })
}

// A trigger unit that is a FIFO, not there, or too big to be one: PID 1
// neither waits nor fails nor reads it whole, and the others count.
func TestForeignTriggerOddFiles(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo.timer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("gone.timer", filepath.Join(dir, "dangling.timer")); err != nil {
		t.Fatal(err)
	}
	const unit = "[Timer]\nUnit=foo.service\n"
	writeUnit(t, dir, "big.timer", unit+strings.Repeat("#\n", maxTriggerText/2))
	writeUnit(t, dir, "good.timer", unit)
	_, warns := sockConvert(t, dir, sockSvc)
	if !sockWarned(warns, "good.timer starts this service") || sockWarned(warns, "big.timer") {
		t.Errorf("warnings %q", warns)
	}
}

// A directory dated after the clock is kept too, or a machine that boots
// with its clock behind reads every timer for each service; one changed
// just now is not.
func TestTriggerLinksKeptWithTheClockBehind(t *testing.T) {
	for _, c := range []struct {
		at   time.Duration
		kept bool
	}{{-time.Hour, true}, {time.Hour, true}, {time.Second, false}} {
		dir := t.TempDir()
		at := time.Now().Add(c.at)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
		triggerLinksIn(dir)
		triggerLinks.Lock()
		_, kept := triggerLinks.dirs[dir]
		triggerLinks.Unlock()
		if kept != c.kept {
			t.Errorf("a directory dated %v from now: kept %v, want %v", c.at, kept, c.kept)
		}
	}
}
