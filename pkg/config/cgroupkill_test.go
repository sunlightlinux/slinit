package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// The root of the cgroup hierarchy holds every process of the machine: a
// service that signals its whole cgroup may not name it.
func TestRootCgroupRefused(t *testing.T) {
	const own = "cgroup = /sys/fs/cgroup/own\n"
	for _, tc := range []struct {
		name, text string
		refused    string
	}{
		{"kill-all", "cgroup = /sys/fs/cgroup\noptions = kill-all-on-stop\n", "options = kill-all-on-stop on cgroup = /sys/fs/cgroup would signal every process"},
		{"run-in-cgroup", "run-in-cgroup = /sys/fs/cgroup/\nkill-mode = control-group\n", "kill-mode = control-group"},
		{"mixed", "cgroup = /sys/fs/cgroup/x/..\nkill-mode = mixed\n", "kill-mode = mixed"},
		{"exit-type", "cgroup = /sys/fs/cgroup\nexit-type = cgroup\n", "exit-type = cgroup"},
		{"delegate", "cgroup = /sys/fs/cgroup\ndelegate = yes\n", "delegate = yes on cgroup = /sys/fs/cgroup would hand over"},
		{"above it", "cgroup = /\noptions = kill-all-on-stop\n", "cgroup = / would"},
		{"relative", "cgroup = .\noptions = kill-all-on-stop\n", "cgroup = . would"},
		{"scripted", "type = scripted\ncgroup = /sys/fs/cgroup\noptions = kill-all-on-stop\n", "kill-all-on-stop"},
		{"in the root alone", "cgroup = /sys/fs/cgroup\n", ""},
		{"empty", "cgroup =\noptions = kill-all-on-stop\n", ""},
		{"internal", "type = internal\ncgroup = /sys/fs/cgroup\noptions = kill-all-on-stop\n", ""},
		{"its own", own + "options = kill-all-on-stop\nkill-mode = control-group\n", ""},
		{"a longer name", "cgroup = /sys/fs/cgroups\noptions = kill-all-on-stop\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.text
			if !strings.Contains(text, "type = ") || strings.Contains(text, "exit-type") {
				text = "type = process\n" + text
			}
			if !strings.Contains(text, "type = internal") {
				text += "command = /bin/true\n"
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "s"), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := NewDirLoader(service.NewServiceSet(&testConsumerLogger{}), []string{dir}).LoadService("s")
			switch {
			case tc.refused == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Errorf("error %v, want one with %q", err, tc.refused)
			}
		})
	}
}

// Two services in one cgroup, of which one signals it whole: said at the
// load of the second, whichever it is.
func TestSharedCgroupKillWarned(t *testing.T) {
	const kill = "options = kill-all-on-stop\n"
	at := func(p string) string { return "cgroup = /sys/fs/cgroup/" + p + "\n" }
	for _, tc := range []struct {
		name, a, b string
		shared     string // the daemon's default cgroup
		want       string // of b
	}{
		{name: "the second signals", a: at("w"), b: at("w") + kill, want: "its stop signals service 'a' too, whose cgroup is /sys/fs/cgroup/w"},
		{name: "the first signals", a: at("w") + kill, b: at("w"), want: "in that of service 'a' (cgroup = /sys/fs/cgroup/w)"},
		{name: "both", a: at("w") + kill, b: at("w/") + kill, want: "its stop signals service 'a' too"},
		{name: "below", a: at("w/in"), b: at("w") + "kill-mode = mixed\n", want: "kill-mode = mixed on cgroup = /sys/fs/cgroup/w: its stop signals"},
		{name: "above", a: at("w") + kill, b: at("w/in"), want: "in that of service 'a'"},
		{name: "a slice", a: at("apps") + kill, b: "slice = apps\n", want: "its cgroup /sys/fs/cgroup/apps/b is in that of service 'a'"},
		{name: "the shared one", b: at("d") + kill, a: "", shared: "/sys/fs/cgroup/d/all", want: "the daemon's shared default cgroup"},
		{name: "nobody signals", a: at("w"), b: at("w")},
		{name: "apart", a: at("w") + kill, b: at("ww") + kill},
		{name: "slices", a: "slice = apps\n" + kill, b: "slice = apps\n" + kill},
		{name: "neither has one", a: kill, b: kill, shared: "/sys/fs/cgroup/d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			old := OnServiceWarning
			OnServiceWarning = func(svc, msg string) { got = append(got, svc+": "+msg) }
			t.Cleanup(func() { OnServiceWarning = old })
			dir := t.TempDir()
			for n, text := range map[string]string{"a": tc.a, "b": tc.b} {
				if err := os.WriteFile(filepath.Join(dir, n), []byte(fmt.Sprintf("type = process\ncommand = /bin/true\n%s", text)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			set := service.NewServiceSet(&testConsumerLogger{})
			set.SetDefaultCgroupPath(tc.shared)
			dl := NewDirLoader(set, []string{dir})
			for _, n := range []string{"a", "b"} {
				if _, err := dl.LoadService(n); err != nil {
					t.Fatal(err)
				}
			}
			if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || !strings.HasPrefix(got[0], "b: ") || !strings.Contains(got[0], tc.want)) {
				t.Errorf("warnings %q, want one with %q", got, tc.want)
			}
		})
	}
}
