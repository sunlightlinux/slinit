package openrcrun

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// shells are the ones a distribution's /bin/sh can be. busybox ash and
// dash are run where they are installed.
func shells(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{"sh": {"sh"}}
	for name, argv := range map[string][]string{
		"dash": {"dash"}, "bash": {"bash", "--posix"}, "busybox": {"busybox", "sh"},
	} {
		if _, err := exec.LookPath(argv[0]); err == nil {
			out[name] = argv
		}
	}
	return out
}

type rig struct {
	t       *testing.T
	shell   []string
	dir     string
	service string
}

func newRig(t *testing.T, shell []string, service, script string) *rig {
	t.Helper()
	r := &rig{t: t, shell: shell, dir: t.TempDir(), service: service}
	r.write("init.d/"+service, "#!/sbin/openrc-run\n"+script, 0o755)
	// The tools print how they are called.
	for _, tool := range []string{"start-stop-daemon", "supervise-daemon"} {
		r.write("bin/slinit-"+tool, "#!/bin/sh\nprintf '%s' \""+tool+"\"\nprintf ' [%s]' \"$@\"\necho\n", 0o755)
	}
	// Whatever start-stop-daemon the machine has, this one is busybox's.
	r.write("bin/busybox", "#!/bin/sh\necho \"busybox was called: $*\"\nexit 1\n", 0o755)
	if err := os.Symlink("busybox", filepath.Join(r.dir, "bin/start-stop-daemon")); err != nil {
		t.Fatal(err)
	}
	r.write("bin/slinitctl", "#!/bin/sh\necho \"  State: ${FAKE_STATE:-STARTED}\"\n", 0o755)
	return r
}

func (r *rig) write(name, text string, mode os.FileMode) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), mode); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) run(action string, env ...string) (string, error) {
	argv := Command(r.shell[0], filepath.Join(r.dir, "rc.conf"), filepath.Join(r.dir, "conf.d"),
		filepath.Join(r.dir, "init.d", r.service), action)
	argv = append(append([]string{}, r.shell[1:]...), argv[1:]...)
	cmd := exec.Command(r.shell[0], argv...)
	cmd.Env = append([]string{"PATH=" + filepath.Join(r.dir, "bin") + ":/usr/bin:/bin",
		"RC_SVCDIR=" + filepath.Join(r.dir, "state")}, env...)
	out, err := cmd.CombinedOutput()
	return strings.ReplaceAll(string(out), r.dir, "DIR"), err
}

func eachShell(t *testing.T, service, script string, f func(t *testing.T, r *rig)) {
	for name, argv := range shells(t) {
		t.Run(name, func(t *testing.T) { f(t, newRig(t, argv, service, script)) })
	}
}

func want(t *testing.T, out, text string) {
	t.Helper()
	if !strings.Contains(out, text) {
		t.Errorf("%q is not in:\n%s", text, out)
	}
}

// The shape of most scripts: variables, and no start or stop.
func TestVariablesOnly(t *testing.T) {
	eachShell(t, "food", `
name="Foo daemon"
command=/usr/sbin/food
command_args="-c '/etc/my foo.conf' $FOOD_OPTS"
pidfile="/run/$RC_SVCNAME.pid"
command_user="foo:bar"
command_background=yes
directory=/var/lib/foo
umask=027
output_log='/var/log/$RC_SVCNAME.log'
error_log='"/var/log/my foo.err"'
output_logger="logger -t \$RC_SVCNAME"
start_stop_daemon_args="--nicelevel 5"
retry=TERM/5
`, func(t *testing.T, r *rig) {
		r.write("conf.d/food", "FOOD_OPTS=--loud\n", 0o644)
		out, err := r.run(ActionStart)
		if err != nil {
			t.Errorf("start: %v", err)
		}
		want(t, out, "start-stop-daemon [--start] [--exec] [/usr/sbin/food] [--background] [--make-pidfile] [--chdir] [/var/lib/foo] "+
			"[--stdout] [/var/log/food.log] [--stderr] [/var/log/my foo.err] [--stdout-logger] [logger -t food] "+
			"[--user] [foo:bar] [--umask] [027] [--pidfile] [/run/food.pid] "+
			"[--nicelevel] [5] [--] [-c] [/etc/my foo.conf] [--loud]\n")
		out, err = r.run(ActionStop)
		if err != nil {
			t.Errorf("stop: %v", err)
		}
		want(t, out, "start-stop-daemon [--stop] [--retry] [TERM/5] [--exec] [/usr/sbin/food] [--pidfile] [/run/food.pid]\n")
	})
}

// A daemon that conf.d has moved since is stopped where it was started.
func TestStopUsesWhatStartUsed(t *testing.T) {
	eachShell(t, "food", "command=/usr/sbin/food\npidfile=${PIDFILE:-/run/food.pid}\n", func(t *testing.T, r *rig) {
		r.run(ActionStart)
		r.write("conf.d/food", "PIDFILE=/run/new.pid\n", 0o644)
		out, _ := r.run(ActionStop)
		want(t, out, "[/run/food.pid]")
		out, _ = r.run(ActionStart)
		want(t, out, "[/run/new.pid]")
	})
}

func TestSupervised(t *testing.T) {
	eachShell(t, "food", `
supervisor=supervise-daemon
command=/usr/sbin/food
command_args=-v
command_args_foreground=--no-daemon
respawn_delay=2
respawn_max=3
respawn_period=60
`, func(t *testing.T, r *rig) {
		out, _ := r.run(ActionStart)
		want(t, out, "supervise-daemon [food] [--start] [--respawn-delay] [2] [--respawn-max] [3] [--respawn-period] [60] "+
			"[/usr/sbin/food] [--] [-v] [--no-daemon]\n")
		out, _ = r.run(ActionStop)
		want(t, out, "supervise-daemon [food] [--stop]\n")
	})
}

// A script's own functions, around and in place of the default ones, and
// a start-stop-daemon of its own.
func TestOwnFunctions(t *testing.T) {
	eachShell(t, "food", `
command=/usr/sbin/food
start_pre() { yesno "$FOOD_CHECK" && echo pre "$SVCNAME $RC_CMD"; }
start() { default_start && echo own; }
start_post() { echo post; }
stop() { ebegin "Stopping it"; start-stop-daemon --stop --name food; eend $?; }
stop_post() { yesno FOOD_CHECK; }
`, func(t *testing.T, r *rig) {
		r.write("rc.conf", "FOOD_CHECK=no\n", 0o644)
		out, err := r.run(ActionStart)
		if err == nil || strings.Contains(out, "start-stop-daemon") {
			t.Errorf("start went on after start_pre failed:\n%s", out)
		}
		r.write("rc.conf.d/10-check.conf", "FOOD_CHECK=yes\n", 0o644)
		out, err = r.run(ActionStart)
		if err != nil {
			t.Errorf("start: %v", err)
		}
		var kept []string
		for _, l := range strings.Split(out, "\n") {
			if l != "" && !strings.HasPrefix(l, " * ") {
				kept = append(kept, strings.Fields(l)[0])
			}
		}
		if got := strings.Join(kept, " "); got != "pre start-stop-daemon own post" {
			t.Errorf("start ran %q:\n%s", got, out)
		}
		want(t, out, "pre food start\n")
		out, err = r.run(ActionStop)
		if err != nil {
			t.Errorf("stop: %v\n%s", err, out)
		}
		want(t, out, "start-stop-daemon [--stop] [--name] [food]\n")
	})
}

func TestRequired(t *testing.T) {
	eachShell(t, "food", "command=/usr/sbin/food\nrequired_dirs=$D\nrequired_files=$F\n", func(t *testing.T, r *rig) {
		if out, err := r.run(ActionStart, "D=/", "F=/nonexistent"); err == nil {
			t.Errorf("started without a required file:\n%s", out)
		} else {
			want(t, out, "/nonexistent is not readable")
		}
		if out, err := r.run(ActionStart, "D=/nonexistent", "F=/dev/null"); err == nil {
			t.Errorf("started without a required directory:\n%s", out)
		}
		if out, err := r.run(ActionStart, "D=/", "F=/dev/null"); err != nil {
			t.Errorf("start: %v\n%s", err, out)
		}
		// The daemon can be stopped after its files are gone.
		if out, err := r.run(ActionStop, "D=/nonexistent", "F=/nonexistent"); err != nil {
			t.Errorf("stop: %v\n%s", err, out)
		}
	})
}

func TestStatus(t *testing.T) {
	eachShell(t, "food", "command=/usr/sbin/food\n", func(t *testing.T, r *rig) {
		if out, err := r.run(ActionStatus); err != nil {
			t.Errorf("status of a started service: %v\n%s", err, out)
		}
		_, err := r.run(ActionStatus, "FAKE_STATE=STOPPED")
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
			t.Errorf("status of a stopped service: %v, want exit 3", err)
		}
	})
}

func TestMistakes(t *testing.T) {
	eachShell(t, "food", "command=/usr/sbin/food\ncommand_background=yes\n", func(t *testing.T, r *rig) {
		if out, err := r.run(ActionStart); err == nil {
			t.Errorf("command_background without a pidfile started:\n%s", out)
		}
	})
	eachShell(t, "food", ". /nonexistent/functions.sh\nstart() { echo ran; }\n", func(t *testing.T, r *rig) {
		if out, err := r.run(ActionStart); err == nil || strings.Contains(out, "ran") {
			t.Errorf("a script that cannot be read started:\n%s", out)
		}
	})
}

// The values kept from start to stop; an empty one is forgotten.
func TestServiceValues(t *testing.T) {
	eachShell(t, "food", `
start() { service_set_value port 80; service_set_value gone x; service_set_value gone; }
stop() { echo "port $(service_get_value port)"; service_get_value gone && echo there; return 0; }
`, func(t *testing.T, r *rig) {
		if out, err := r.run(ActionStart); err != nil {
			t.Fatalf("start: %v\n%s", err, out)
		}
		if out, err := r.run(ActionStop); err != nil || out != "port 80\n" {
			t.Errorf("stop: %v, %q", err, out)
		}
	})
}

// conf.d is read before depend, and adds dependencies of its own. The
// script's other functions are not run, and slinit is not asked.
func TestDepend(t *testing.T) {
	eachShell(t, "food-ng", `
command=/usr/sbin/food
depend() {
	need net $FOOD_NEED
	use dns "a b"
	after *
	service_started foo && need never
	provide mta
}
`, func(t *testing.T, r *rig) {
		r.write("conf.d/food-ng", "FOOD_NEED=database\nrc_need='!net extra'\n", 0o644)
		r.write("rc.conf", "rc_food_ng_after=late\n", 0o644)
		out, err := r.run(ActionDepend)
		if err != nil {
			t.Errorf("depend: %v", err)
		}
		var got []string
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			if !strings.HasPrefix(l, "after ") || l == "after late" {
				got = append(got, l)
			}
		}
		const exp = "need net|need database|use dns|use a|use b|provide mta|need !net|need extra|after late"
		if s := strings.Join(got, "|"); s != exp {
			t.Errorf("got  %s\nwant %s", s, exp)
		}
	})
}

// netns and vrf say which network the daemon is for: it must not run in
// the host's.
func TestNetworkNamespace(t *testing.T) {
	const script = "command=/usr/sbin/food\nnetns=${NS-blue}\nvrf=$VRF\nsupervisor=$SUP\n"
	eachShell(t, "food", script, func(t *testing.T, r *rig) {
		r.write("bin/ip", "#!/bin/sh\nprintf 'ip %s %s %s, ' \"$1\" \"$2\" \"$3\"\nshift 3\nexec \"$@\"\n", 0o755)
		for _, c := range []struct {
			env  []string
			want string
		}{
			{nil, "ip netns exec blue, start-stop-daemon [--start]"},
			{[]string{"SUP=supervise-daemon"}, "ip netns exec blue, supervise-daemon [food] [--start]"},
			{[]string{"NS=", "VRF=red"}, "ip vrf exec red, start-stop-daemon [--start]"},
			{[]string{"VRF=red"}, "ip netns exec blue, ip vrf exec red, start-stop-daemon [--start]"},
		} {
			out, err := r.run(ActionStart, c.env...)
			if strings.Contains(out, "multi-call binary") {
				t.Skip("this busybox runs its own ip, not the one in PATH")
			}
			if err != nil || !strings.Contains(out, c.want) {
				t.Errorf("%v: %v\n%s\nwant %s", c.env, err, out, c.want)
			}
		}
	})
}

func TestReadyIsNotify(t *testing.T) {
	eachShell(t, "food", "command=/usr/sbin/food\nready=fd:3\n", func(t *testing.T, r *rig) {
		out, _ := r.run(ActionStart)
		want(t, out, "[--notify] [fd:3]")
	})
}

// conf.d/NAME.RUNLEVEL is read in place of conf.d/NAME, also when the last
// thing in it is a test that does not hold.
func TestRunlevelConfIsRead(t *testing.T) {
	eachShell(t, "food", "start() { echo \"$WHO\"; }\n", func(t *testing.T, r *rig) {
		r.write("conf.d/food", "WHO=plain\n", 0o644)
		r.write("conf.d/food.default", "WHO=runlevel\n[ -n \"\" ] && WHO=never\n", 0o644)
		if out, _ := r.run(ActionStart); out != "runlevel\n" {
			t.Errorf("%q", out)
		}
	})
}
