package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// With nothing but a pidfile to go by, a symlink in a directory others
// can write says nothing about who chose the pid, whoever owns the file
// it leads to.
func TestPidfileOnlyRefusesAPlantedSymlink(t *testing.T) {
	pid := startSleep(t).Process.Pid
	mine, open := t.TempDir(), t.TempDir()
	// Under umask 002 the group could write it, and the link be refused.
	if err := os.Chmod(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(mine, "other.pid")
	writeFile(t, other, strconv.Itoa(pid)+"\n", 0o644)

	kept := filepath.Join(mine, "link.pid")
	if err := os.Symlink("other.pid", kept); err != nil {
		t.Fatal(err)
	}
	if pids, err := FindMatchingPIDs(MatchCriteria{PidFile: kept, UID: -1}); err != nil || len(pids) != 1 {
		t.Errorf("a link in a directory of ours: %v, %v; want %d", pids, err, pid)
	}

	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(open, "svc.pid")
	if err := os.Symlink(other, planted); err != nil {
		t.Fatal(err)
	}
	if pids, err := FindMatchingPIDs(MatchCriteria{PidFile: planted, UID: -1}); err == nil {
		t.Errorf("a link in a directory anyone can write was followed to %v", pids)
	}
}

func TestPidfileIsReadUpToALimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "svc.pid")
	writeFile(t, path, strings.Repeat(" ", 1<<20)+"4242\n", 0o644)
	if pid, err := readPIDFile(path); err != nil || pid != 0 {
		t.Errorf("pid %d, %v from behind a megabyte of blanks; want none", pid, err)
	}
}

// An id that does not fit is not cut to one that does: 4294967296 is not
// root, and 4294967295 is "no change" to the kernel.
func TestIDsOutOfRangeAreRefused(t *testing.T) {
	for _, s := range []string{"4294967296", "4294967295", "-1", "-5"} {
		if id, err := lookupUID(s); err == nil {
			t.Errorf("uid %s accepted as %d", s, id)
		}
		if id, err := lookupGID(s); err == nil {
			t.Errorf("gid %s accepted as %d", s, id)
		}
	}
	if id, err := lookupUID("4294967294"); err != nil || id != 4294967294 {
		t.Errorf("uid 4294967294: %d, %v", id, err)
	}
}

// --chuid "$USER_OF_SERVICE" with the variable unset started the daemon
// as the caller, root.
func TestAnEmptyUserIsRefused(t *testing.T) {
	for _, args := range [][]string{
		{"-S", "-x", "/x", "--chuid", ""}, {"-S", "-x", "/x", "--user", ""},
		{"-S", "-x", "/x", "--chuid", ":daemon"}, {"-S", "-x", "/x", "--group", ""},
		{"-S", "-x", "/x", "--chuid="},
	} {
		if opts, _, err := parseArgs(args); err == nil {
			t.Errorf("%q accepted: chuid %q user %q group %q", args, opts.ChUID, opts.MatchUser, opts.Group)
		}
	}
}

func TestAnEmptyAttachedValueDoesNotTakeTheNextArgument(t *testing.T) {
	opts, _, err := parseArgs([]string{"--stop", "--pidfile=", "--name", "foo"})
	if err != nil || opts.PidFile != "" || opts.Name != "foo" {
		t.Errorf("pidfile %q name %q, %v; want \"\" and foo", opts.PidFile, opts.Name, err)
	}
}

// shell is the options that run script with sh. The script has to write
// its pid to $PIDOUT first if it stays, so that killOwn can end it.
func shell(t *testing.T, script string) (opts Options, pidOut string) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	pidOut = filepath.Join(t.TempDir(), "pid")
	return Options{Mode: "start", Startas: sh, Name: "no-such-process", Signal: syscall.SIGTERM,
		Args: []string{"-c", script}, Env: []string{"PIDOUT=" + pidOut}, Quiet: true}, pidOut
}

// waitContent waits for path to hold a whole line and returns it.
func waitContent(t *testing.T, path string) string {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if b, _ := os.ReadFile(path); strings.HasSuffix(string(b), "\n") {
			return strings.TrimSpace(string(b))
		}
		if time.Now().After(end) {
			t.Fatalf("%s was not written", path)
		}
	}
}

// killOwn ends the process that wrote its pid to pidOut.
func killOwn(t *testing.T, pidOut string) {
	t.Helper()
	if pid, err := strconv.Atoi(waitContent(t, pidOut)); err == nil && pid > 1 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// The output of a daemon in the background goes to /dev/null; opened
// for reading only, each write of the daemon failed with EBADF.
func TestBackgroundDaemonCanWriteItsOutput(t *testing.T) {
	out := filepath.Join(t.TempDir(), "result")
	opts, _ := shell(t, `r=ok; echo x || r=stdout; echo x >&2 || r="$r stderr"; echo "$r" > "$OUT"`)
	opts.Env = append(opts.Env, "OUT="+out)
	opts.Background = true
	if code := cmdStart(opts); code != exitOK {
		t.Fatalf("cmdStart = %d", code)
	}
	if got := waitContent(t, out); got != "ok" {
		t.Errorf("writing failed: %s", got)
	}
}

// A FIFO somebody left at the log's path does not hold --start.
func TestLogRedirectionDoesNotBlockOnAFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, opts := range []Options{{Stdout: path}, {Stderr: path}} {
		done := make(chan error, 1)
		go func() { done <- setupStdio(&exec.Cmd{}, opts) }()
		select {
		case err := <-done:
			if err == nil {
				t.Error("a FIFO nobody reads was accepted as a log")
			}
		case <-time.After(5 * time.Second):
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			<-done
			if err == nil {
				f.Close()
			}
			t.Error("blocked on a FIFO")
		}
	}
}

func TestLogRedirectionIsBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	cmd := &exec.Cmd{}
	if err := setupStdio(cmd, Options{Stdout: path}); err != nil {
		t.Fatal(err)
	}
	f := cmd.Stdout.(*os.File)
	defer f.Close()
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETFL, 0)
	if errno != 0 || flags&syscall.O_NONBLOCK != 0 || flags&syscall.O_APPEND == 0 {
		t.Errorf("flags %#o, %v: want O_APPEND and not O_NONBLOCK", flags, errno)
	}
}

// A descriptor of the script that calls us (a lock it holds) is not the
// daemon's to keep open.
func TestBackgroundDaemonInheritsNoDescriptors(t *testing.T) {
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil { // without close-on-exec
		t.Fatal(err)
	}
	defer syscall.Close(p[0])
	defer syscall.Close(p[1])
	sleep := sleepBinary(t)
	pid, _, err := spawn(sleep, []string{sleep, "60"}, Options{Background: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	waitExe(t, pid, sleep)
	for _, fd := range p {
		want, _ := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
		if got, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/" + strconv.Itoa(fd)); got == want {
			t.Errorf("the daemon holds our descriptor %d (%s)", fd, got)
		}
	}
}

// --signal alone, OpenRC's form for a reload: the signal is sent, nothing
// is waited for, and 1 says there was no process.
func TestSignalAlone(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "svc.pid")
	opts, pidOut := shell(t, `trap 'echo got > "$PIDOUT.hup"' HUP; echo $$ > "$PIDOUT"; while :; do sleep 0.05; done`)
	opts.Background, opts.PidFile, opts.MakePidfile, opts.Name = true, pidfile, true, ""
	if code := cmdStart(opts); code != exitOK {
		t.Fatalf("cmdStart = %d", code)
	}
	defer killOwn(t, pidOut)
	waitContent(t, pidOut) // the trap is set

	sig, _, err := parseArgs([]string{"--signal", "HUP", "--pidfile", pidfile, "--quiet"})
	if err != nil || sig.Mode != "stop" {
		t.Fatalf("--signal alone: mode %q, %v", sig.Mode, err)
	}
	if code := cmdStop(sig); code != exitOK {
		t.Errorf("--signal = %d, want 0", code)
	}
	waitContent(t, pidOut+".hup")
	if _, err := os.Stat(pidfile); err != nil {
		t.Errorf("--signal removed the pidfile: %v", err)
	}

	sig.PidFile = filepath.Join(t.TempDir(), "none.pid")
	if code := cmdStop(sig); code != exitAlready {
		t.Errorf("--signal with no process = %d, want %d", code, exitAlready)
	}
}

// A daemon that dies within --wait did not start.
func TestWaitReportsADaemonThatDied(t *testing.T) {
	opts, _ := shell(t, "exit 1")
	opts.Background, opts.Wait = true, 1500
	if code := cmdStart(opts); code == exitOK {
		t.Error("--start --wait reported success for a daemon that died")
	}
	opts, pidOut := shell(t, `echo $$ > "$PIDOUT"; exec sleep 60`)
	opts.Background, opts.Wait = true, 100
	if code := cmdStart(opts); code != exitOK {
		t.Errorf("--start --wait = %d for a daemon that runs", code)
	}
	killOwn(t, pidOut)
}

// Without --background the pidfile is there while the program runs, not
// once it is over.
func TestForegroundPidfileIsThereWhileItRuns(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "svc.pid")
	out := filepath.Join(t.TempDir(), "result")
	opts, _ := shell(t, `n=0; while [ ! -s "$PF" ] && [ $n -lt 100 ]; do sleep 0.05; n=$((n+1)); done
		if [ "$(cat "$PF")" = $$ ]; then echo ok; else echo no; fi > "$OUT"; exit 0`)
	opts.Env = append(opts.Env, "PF="+pidfile, "OUT="+out)
	opts.PidFile, opts.MakePidfile, opts.Name = pidfile, true, ""
	if code := cmdStart(opts); code != exitOK {
		t.Fatalf("cmdStart = %d", code)
	}
	if got := waitContent(t, out); got != "ok" {
		t.Error("the program did not see its pidfile")
	}
}

// The pidfile of a daemon that crashed does not say the new one is ready.
func TestReadinessIgnoresAStalePidfile(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "svc.pid")
	writeFile(t, pidfile, "999999999\n", 0o644)
	opts, pidOut := shell(t, `echo $$ > "$PIDOUT"; exec sleep 60`)
	opts.Background, opts.PidFile, opts.Name, opts.Notify, opts.Wait = true, pidfile, "", "readiness=pidfile", 300
	code := cmdStart(opts)
	killOwn(t, pidOut)
	if code == exitOK {
		t.Error("a stale pidfile was taken for readiness")
	}
}

// slinit-runner needs root's privileges to narrow the bounding set and to
// enter a chroot, so it changes the user itself.
func TestRunnerChangesTheUserItself(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "args")
	writeFile(t, filepath.Join(dir, "slinit-runner"), "#!/bin/sh\nfor a; do printf '%s ' \"$a\"; done > "+out+".tmp\necho >> "+out+".tmp\nmv "+out+".tmp "+out+"\n", 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	pid, _, err := spawn("/bin/true", []string{"/bin/true"}, Options{Background: true,
		ChUID: "12345:23456", ChDir: "/usr", Capabilities: "cap_net_bind_service"})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	_ = pid
	args := " " + waitContent(t, out) + " "
	for _, want := range []string{"--run-as-uid=12345", "--run-as-gid=23456", "--supp-gid=23456", "--chdir=/usr", "--ambient-cap=10"} {
		if !strings.Contains(args, " "+want+" ") {
			t.Errorf("no %s in%s", want, args)
		}
	}
}
