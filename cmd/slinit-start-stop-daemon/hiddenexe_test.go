package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// hideExe makes /proc/PID/exe unreadable, as it is for a daemon of
// another user without CAP_SYS_PTRACE.
func hideExe(t *testing.T) {
	t.Helper()
	old := readExeLink
	readExeLink = func(string) (string, error) { return "", os.ErrPermission }
	t.Cleanup(func() { readExeLink = old })
}

// TestExecWithoutPtrace: root in a container may signal a daemon that
// runs as another user, but not read its /proc/PID/exe. --exec matched
// nothing: --stop left the daemon running and --start ran one more. The
// process the pidfile names is told by its arguments.
func TestExecWithoutPtrace(t *testing.T) {
	dir := t.TempDir()
	bin := copySelf(t, filepath.Join(dir, "hiddendaemon-long"))
	if err := os.Mkdir(filepath.Join(dir, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := copySelf(t, filepath.Join(dir, "other", "hiddendaemon-long"))
	pid := startSleeper(t, bin, nil)
	pidfile := filepath.Join(dir, "svc.pid")
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hideExe(t)
	for _, tc := range []struct {
		exec, pidfile string
		want          []int
	}{
		{bin, pidfile, []int{pid}},
		{other, pidfile, nil}, // the same name, another path
		{bin, "", nil},        // anyone can choose its arguments
		{filepath.Join(dir, "nope"), pidfile, nil},
	} {
		got, err := FindMatchingPIDs(MatchCriteria{Exec: tc.exec, PidFile: tc.pidfile, UID: -1})
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("--exec %s --pidfile %q matched %v, %v; want %v", tc.exec, tc.pidfile, got, err, tc.want)
		}
	}
}

// The same for a script: what it was called as names the interpreter.
func TestScriptWithoutPtrace(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "scriptdaemon")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env sh\necho ready\nread x\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pid := startReady(t, script)
	pidfile := filepath.Join(dir, "svc.pid")
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hideExe(t)
	got, err := FindMatchingPIDs(MatchCriteria{Exec: script, PidFile: pidfile, UID: -1})
	if err != nil || !slices.Equal(got, []int{pid}) {
		t.Errorf("matched %v, %v; want %d", got, err, pid)
	}
}

// Daemons write a title over their arguments, which then is the first of
// them, with blanks in it. BIN is the path of the program.
func TestTitleWithoutPtrace(t *testing.T) {
	for _, tc := range []struct{ name, title string }{
		{"redis-server", "BIN 127.0.0.1:6379"},
		{"redis-server", "/proc/self/exe 127.0.0.1:6379"},
		{"nginx", "nginx: master process BIN -c /etc/nginx/nginx.conf"},
		{"sshd", "sshd: BIN [listener] 0 of 10-100 startups"},
		{"postgres", "postgres: checkpointer "},
		{"php-fpm", "php-fpm: master process (/etc/php-fpm.conf)"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			dir := t.TempDir()
			bin := copySelf(t, filepath.Join(dir, tc.name))
			_, pidfile := startAs(t, bin, strings.ReplaceAll(tc.title, "BIN", bin))
			hideExe(t)
			if !found(t, MatchCriteria{Exec: bin, PidFile: pidfile}) {
				t.Error("the daemon its pidfile names is not found")
			}
			if found(t, MatchCriteria{Exec: bin, UID: -1}) {
				t.Error("found by its title without a pidfile")
			}
			if found(t, MatchCriteria{Exec: filepath.Join(dir, "other"), PidFile: pidfile}) {
				t.Error("a process of another name matched")
			}
		})
	}

	// The path in a title counts whatever the task is called.
	dir := t.TempDir()
	bin := copySelf(t, filepath.Join(dir, "redis-server"))
	_, pidfile := startAs(t, copySelf(t, filepath.Join(dir, "valkey-server")), bin+" *:6379")
	hideExe(t)
	if !found(t, MatchCriteria{Exec: bin, PidFile: pidfile}) {
		t.Error("the daemon whose title begins with --exec is not found")
	}

	// Where the arguments are as they were given, the first is the path.
	_, pidfile = startAs(t, bin, "/opt/my redis/redis-server", "--port", "1")
	if found(t, MatchCriteria{Exec: bin, PidFile: pidfile}) {
		t.Error("a program of the same name at another path matched")
	}
}

// TestSearchNamesWhatItCouldNotSee: --stop --exec without a pidfile said
// "no matching process", exit 0, with the daemon running.
func TestSearchNamesWhatItCouldNotSee(t *testing.T) {
	bin := copySelf(t, filepath.Join(t.TempDir(), "unseendaemon"))
	pid := startSleeper(t, bin, nil)
	there := 0
	t.Run("another namespace", func(t *testing.T) {
		there = startSleeper(t, bin, &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID})
		hideExe(t)
		if _, unseen, err := findPIDs(MatchCriteria{Exec: bin, UID: -1}); err != nil || !slices.Equal(unseen, []int{pid}) {
			t.Errorf("unseen %v, %v; want %d, and not %d", unseen, err, pid, there)
		}
	})
	if _, unseen, err := findPIDs(MatchCriteria{Exec: bin, UID: -1}); err != nil || len(unseen) != 0 {
		t.Errorf("unseen %v, %v with nothing hidden", unseen, err)
	}
	hideExe(t)
	for _, tc := range []struct {
		m    MatchCriteria
		want []int
	}{
		{MatchCriteria{Exec: bin, UID: -1}, []int{pid}},
		{MatchCriteria{Exec: bin, UID: os.Getuid() + 1}, nil},
		{MatchCriteria{Exec: bin + "x", UID: -1}, nil},
	} {
		pids, unseen, err := findPIDs(tc.m)
		if err != nil || len(pids) != 0 || !slices.Equal(unseen, tc.want) {
			t.Errorf("%s of uid %d: matched %v, unseen %v, %v; want none and %v", tc.m.Exec, tc.m.UID, pids, unseen, err, tc.want)
		}
	}
}

func TestUnseenWarning(t *testing.T) {
	m := MatchCriteria{Exec: "/usr/sbin/foo"}
	if got := unseenWarning(m, nil); got != "" {
		t.Errorf("nothing unseen: %q", got)
	}
	if got := unseenWarning(m, []int{7, 8}); !strings.Contains(got, "pid 7 8 may be \"/usr/sbin/foo\"") {
		t.Errorf("two unseen: %q", got)
	}
	many := make([]int, 500)
	for i := range many {
		many[i] = 1000 + i
	}
	if got := unseenWarning(m, many); !strings.Contains(got, "1009 and 490 more") || strings.Contains(got, "1010") {
		t.Errorf("many unseen: %q", got)
	}
}

// /usr/bin/postgres is a link to /usr/libexec/postgresql/postgres, and
// pg_ctl starts it as the latter: --stop with its pidfile found nothing.
func TestLinkTargetWithoutPtrace(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"libexec", "other"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := copySelf(t, filepath.Join(dir, "libexec", "postgres"))
	link, applet := filepath.Join(dir, "postgres"), filepath.Join(dir, "crond")
	for _, l := range []string{link, applet} {
		if err := os.Symlink(bin, l); err != nil {
			t.Fatal(err)
		}
	}
	other := copySelf(t, filepath.Join(dir, "other", "postgres"))
	hideExe(t)
	for _, tc := range []struct {
		argv0, exec string
		want        bool
	}{
		{bin, link, true},
		{bin + " -D /data", link, true},
		{bin, applet, false},
		{other, link, false},
	} {
		_, pidfile := startAs(t, bin, tc.argv0)
		if got := found(t, MatchCriteria{Exec: tc.exec, PidFile: pidfile}); got != tc.want {
			t.Errorf("--exec %s, running as %q: %v, want %v", tc.exec, tc.argv0, got, tc.want)
		}
	}
}
