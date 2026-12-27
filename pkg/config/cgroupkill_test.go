package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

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
		{name: "exit-type first", a: at("w") + "exit-type = cgroup\n", b: at("w"), want: "in that of service 'a'"},
		{name: "exit-type second", a: at("w"), b: at("w") + "exit-type = cgroup\n", want: "its stop signals service 'a' too"},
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

// A symlink to the root is the root.
func TestRootCgroupBySymlinkRefused(t *testing.T) {
	link := filepath.Join(t.TempDir(), "l")
	if err := os.Symlink("/", link); err != nil {
		t.Fatal(err)
	}
	desc := &ServiceDescription{Type: service.TypeProcess, KillMode: service.KillModeMixed, CgroupPath: link}
	if rootCgroupProblem(desc) == "" {
		t.Error("not refused")
	}
}

// The cgroup slinit is in is no more a service's to signal than the root.
func TestDaemonCgroupRefused(t *testing.T) {
	const own = "/sys/fs/cgroup/m/init.scope"
	for _, tc := range []struct{ text, refused string }{
		{"cgroup = " + own + "\noptions = kill-all-on-stop\n", "options = kill-all-on-stop on cgroup = " + own},
		{"cgroup = " + own + "/\nexit-type = cgroup\n", "would signal slinit too"},
		{"cgroup = /sys/fs/cgroup/m\nkill-mode = mixed\n", "or one above it"},
		{"cgroup = sys/fs/cgroup/m\ndelegate = yes\n", "would hand over slinit too"},
		{"cgroup = " + own + "\n", ""},
		{"cgroup = " + own + "/x\noptions = kill-all-on-stop\n", ""},
		{"cgroup = /sys/fs/cgroup/web\ndelegate = yes\nkill-mode = control-group\n", ""},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "s"), []byte("type = process\ncommand = /bin/true\n"+tc.text), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, daemon := range []bool{true, false} {
			dl := NewDirLoader(service.NewServiceSet(&testConsumerLogger{}), []string{dir})
			want := ""
			if daemon {
				dl.SetHoldsDaemon(func(p string) bool { return underPath(own, p) })
				want = tc.refused
			}
			_, err := dl.LoadService("s")
			if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Errorf("daemon %v, %q: error %v, want %q", daemon, tc.text, err, want)
			}
		}
	}
}

// The index of the services that signal their cgroup follows a reload.
func TestSharedCgroupKillAfterReload(t *testing.T) {
	set := service.NewServiceSet(&testConsumerLogger{})
	a := service.NewProcessService(set, "a")
	a.Record().SetCgroupPath("/sys/fs/cgroup/w")
	set.AddService(a)
	by := func() string {
		if s, d := set.CgroupSignalledBy("/sys/fs/cgroup/w/b", "b"); s != nil {
			return s.Name() + " " + d
		}
		return ""
	}
	const found = "a /sys/fs/cgroup/w"
	for i, step := range []struct {
		do   func()
		want string
	}{
		{func() {}, ""},
		{func() { a.Record().SetKillMode(service.KillModeMixed) }, found},
		{func() { a.Record().SetKillMode(service.KillModeProcess) }, ""},
		{func() { a.Record().SetFlags(service.ServiceFlags{KillAllOnStop: true}) }, found},
		{func() { a.Record().SetFlags(service.ServiceFlags{}) }, ""},
		{func() { a.SetExitType(service.ExitTypeCgroup) }, found},
		{func() { a.Record().SetCgroupPath("/sys/fs/cgroup/v") }, ""},
		{func() { a.Record().SetCgroupPath("/sys/fs/cgroup/w") }, found},
		{func() { set.RemoveService(a) }, ""},
	} {
		if step.do(); by() != step.want {
			t.Errorf("step %d: %q, want %q", i, by(), step.want)
		}
	}
	bg := service.NewBGProcessService(set, "a")
	bg.Record().SetCgroupPath("/sys/fs/cgroup/w")
	set.AddService(bg)
	for _, step := range []struct {
		exit service.ExitType
		want string
	}{{service.ExitTypeMain, ""}, {service.ExitTypeCgroup, found}, {service.ExitTypeMain, ""}} {
		if bg.SetExitType(step.exit); by() != step.want {
			t.Errorf("bgprocess, exit-type %v: %q, want %q", step.exit, by(), step.want)
		}
	}
}

// Thousands of services in one cgroup that none of them signals: the check of
// each looked at all the others. In CPU time of the thread, which other work
// of the machine changes little.
func TestSharedCgroupKillCostLinear(t *testing.T) {
	old := OnServiceWarning
	OnServiceWarning = func(_, msg string) { t.Error(msg) }
	t.Cleanup(func() { OnServiceWarning = old })
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cpu := func() time.Duration {
		var u unix.Rusage
		if err := unix.Getrusage(unix.RUSAGE_THREAD, &u); err != nil {
			t.Fatal(err)
		}
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	run := func(n int) time.Duration {
		set := service.NewServiceSet(&testReloadLogger{})
		dl := NewDirLoader(set, nil)
		begin := cpu()
		for i := range n {
			name := fmt.Sprintf("s%d", i)
			dl.warnCgroupKillsOthers(name, &ServiceDescription{Type: service.TypeProcess, CgroupPath: "/sys/fs/cgroup/z"})
			s := service.NewProcessService(set, name)
			s.Record().SetCgroupPath("/sys/fs/cgroup/z")
			set.AddService(s)
		}
		return cpu() - begin
	}
	const n = 1000
	small, big := time.Duration(1<<62), time.Duration(1<<62)
	for round := 0; round < 5 || round < 30 && big > 9*small; round++ {
		small, big = min(small, run(n)), min(big, run(4*n))
	}
	if ratio := float64(big) / float64(small); ratio > 9 {
		t.Errorf("4 times the services cost %.1f times the check, want about 4", ratio)
	}
}
