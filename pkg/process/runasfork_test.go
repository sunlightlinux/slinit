package process

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// openDir is a directory any user may enter.
func openDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "slinit-runas")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeProgram(t *testing.T, path, text string, mode os.FileMode) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// slowProgram returns a program whose exec does not get on until release
// is called: this process has a lease on the file.
func slowProgram(t *testing.T) (path string, release func()) {
	t.Helper()
	signal.Ignore(syscall.SIGIO)
	path = writeProgram(t, filepath.Join(openDir(t), "prog"), "#!/bin/sh\nexit 7\n", 0o755)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_WRLCK); err != nil {
		f.Close()
		t.Skipf("no lease: %v", err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			// A child before its exec has the descriptor too.
			_, _ = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
			f.Close()
		}
	}
	t.Cleanup(release)
	return path, release
}

const heldAfter = 10 * time.Second

// A command that runs as another user does not hold slinit up before its
// exec: StartProcess returns, and Running says when it runs.
func TestRunAsStartDoesNotWaitForTheExec(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	prog, release := slowProgram(t)
	p := ExecParams{Command: []string{prog}, RunAsUID: 1, RunAsGID: 1, RunnerPath: buildRunner(t), Running: make(chan bool, 1)}
	began := make(chan error, 1)
	var exit <-chan ChildExit
	go func() {
		var err error
		_, exit, err = StartProcess(p)
		began <- err
	}()
	select {
	case err := <-began:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(heldAfter):
		release()
		<-began
		t.Fatal("StartProcess waits for the exec")
	}
	select {
	case <-p.Running:
		t.Error("reported as running before its exec")
	case <-time.After(50 * time.Millisecond):
	}
	if n := runnersStarting.Load(); n != 1 {
		t.Errorf("%d runners counted as starting, want 1", n)
	}
	release()
	select {
	case <-p.Running:
	case <-time.After(heldAfter):
		t.Fatal("not reported as running")
	}
	if n := runnersStarting.Load(); n != 0 {
		t.Errorf("%d runners counted as starting once it runs", n)
	}
	if e := <-exit; e.ExecErr != nil || e.Status.ExitStatus() != 7 {
		t.Errorf("exit %+v, want status 7", e)
	}
}

func TestRunAsAdhocDoesNotWaitForTheExec(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	SetAdhocRunner(buildRunner(t))
	defer SetAdhocRunner("")
	prog, release := slowProgram(t)
	cmd := exec.Command(prog)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1, Gid: 1}}
	started, ended := make(chan int, 1), make(chan error, 1)
	go func() { ended <- RunAdhocStarted(cmd, func(pid int) { started <- pid }) }()
	select {
	case <-started:
	case <-time.After(heldAfter):
		t.Error("the fork waits for the exec")
	}
	release()
	if err := <-ended; err == nil || err.Error() != "exit status 7" {
		t.Errorf("error %v, want exit status 7", err)
	}
}

// Started through the runner or directly, a command as another user is the
// same process, and fails to start for the same reason.
func TestRunAsThroughTheRunnerIsTheSame(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	runner := buildRunner(t)
	defer SetAdhocRunner("")
	dir := openDir(t)
	show := `id -u; id -g; id -G; pwd; echo "$0 $*"; umask; ulimit -Sn; ulimit -Hn; env | sed -n 's/^\([A-Za-z_]*\)=.*/name \1/p' | sort; echo "$A $PWD"; ls /proc/self/fd; grep -E '^(Sig|Cap|NoNew|Groups)' /proc/self/status`
	script := writeProgram(t, filepath.Join(dir, "show"), "#!/bin/sh\n"+show+"\n", 0o755)
	private := filepath.Join(dir, "private")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]ExecParams{
		"a script":               {Command: []string{script, "a", "b c"}},
		"a name in the PATH":     {Command: []string{"sh", "-c", show, "x"}},
		"a name in its own PATH": {Command: []string{"show", "x"}, Env: []string{"PATH=" + dir + ":/usr/bin:/bin"}},
		"the name it is given":   {Command: []string{"cat", "/proc/self/cmdline"}},
		"argv[0]":                {Command: []string{"/bin/sh", "-c", "cat /proc/self/cmdline; echo $0"}, Argv0: "other"},
		"a directory":            {Command: []string{script}, WorkingDir: dir},
		"a relative path":        {Command: []string{"./show"}, WorkingDir: dir},
		"groups":                 {Command: []string{script}, SupplementaryGIDs: []uint32{3, 4}},
		"a user namespace": {Command: []string{script}, Cloneflags: syscall.CLONE_NEWUSER,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: 0, Size: 1}, {ContainerID: 1, HostID: 1, Size: 100}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: 0, Size: 1}, {ContainerID: 1, HostID: 1, Size: 100}}},
		"a user namespace without root": {Command: []string{script}, Cloneflags: syscall.CLONE_NEWUSER,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 1, HostID: 1, Size: 100}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: 1, HostID: 1, Size: 100}}},
		"its environment":       {Command: []string{script}, Env: []string{"A=b", "EMPTY="}},
		"an exit status":        {Command: []string{"/bin/sh", "-c", "exit 2"}},
		"a missing one":         {Command: []string{"/nonexistent/prog"}},
		"a missing name":        {Command: []string{"no-such-command-here"}},
		"not executable":        {Command: []string{writeProgram(t, filepath.Join(dir, "plain"), "#!/bin/sh\n", 0o644)}},
		"not a program":         {Command: []string{writeProgram(t, filepath.Join(dir, "junk"), "junk\n", 0o755)}},
		"no interpreter":        {Command: []string{writeProgram(t, filepath.Join(dir, "interp"), "#!/nonexistent/sh\n", 0o755)}},
		"a missing directory":   {Command: []string{script}, WorkingDir: "/nonexistent"},
		"a directory not its":   {Command: []string{script}, WorkingDir: private},
		"a program not its own": {Command: []string{writeProgram(t, filepath.Join(private, "p"), "#!/bin/sh\n", 0o755)}},
	} {
		t.Run(name, func(t *testing.T) {
			p.RunAsUID, p.RunAsGID = 1, 2
			run := func(runner string) string {
				out, err := os.Create(filepath.Join(t.TempDir(), "out"))
				if err != nil {
					t.Fatal(err)
				}
				defer out.Close()
				p := p
				p.RunnerPath, p.OutputPipe = runner, out
				_, ch, err := StartProcess(p)
				how := "started"
				if err != nil {
					how = err.Error()
				} else if e := <-ch; e.ExecErr != nil {
					how = e.ExecErr.Error()
				} else {
					how += " " + e.Status.Signal().String() + " " + string(rune('0'+e.Status.ExitStatus()))
				}
				b, _ := os.ReadFile(out.Name())
				return how + "\n" + string(b)
			}
			direct, through := run(""), run(runner)
			if direct != through {
				t.Errorf("directly, and through the runner:\n%s", differing(direct, through))
			}
			adhoc := func(runner string) string {
				SetAdhocRunner(runner)
				cmd := exec.Command(p.Command[0], p.Command[1:]...)
				if p.Argv0 != "" {
					cmd.Args[0] = p.Argv0
				}
				cmd.Dir, cmd.Env = p.WorkingDir, p.Env
				cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1, Gid: 2, Groups: p.SupplementaryGIDs}}
				var b bytes.Buffer
				cmd.Stdout, cmd.Stderr = &b, &b
				err := RunAdhoc(cmd)
				if err == nil {
					return "done\n" + b.String()
				}
				return err.Error() + "\n" + b.String()
			}
			if direct, through := adhoc(""), adhoc(runner); direct != through {
				t.Errorf("RunAdhoc, directly, and through the runner:\n%s", differing(direct, through))
			}
		})
	}
}

// differing is the lines only one of them has.
func differing(a, b string) string {
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	var out []string
	for _, l := range la {
		if !slices.Contains(lb, l) {
			out = append(out, "- "+strconv.Quote(l))
		}
	}
	for _, l := range lb {
		if !slices.Contains(la, l) {
			out = append(out, "+ "+strconv.Quote(l))
		}
	}
	return strings.Join(out, "\n")
}

// fakeRunner is a file that looks like a runner of this version, or of one
// that did not report its exec.
func fakeRunner(t *testing.T, path string, reports bool) string {
	t.Helper()
	text := "#!/bin/sh\nwhile [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n"
	if reports {
		text += "# " + ExecStatusEnv + "\n"
	}
	return writeProgram(t, path, text, 0o755)
}

// emptyCgroups is a cgroup tree without limits, so that the test host's do
// not matter.
func emptyCgroups(t *testing.T) string {
	old := cgroupRoot
	cgroupRoot = t.TempDir()
	t.Cleanup(func() { cgroupRoot = old })
	return cgroupRoot
}

// What goes through the runner for its user alone.
func TestRunAsNeedsRunner(t *testing.T) {
	emptyCgroups(t)
	runner := filepath.Join(t.TempDir(), "runner")
	fakeRunner(t, runner, true)
	uid := uint32(os.Geteuid()) + 1
	for _, tc := range []struct {
		name string
		p    ExecParams
		want bool
	}{
		{"another user", ExecParams{RunnerPath: runner, RunAsUID: uid}, true},
		{"root", ExecParams{RunnerPath: runner, RunAsGID: 5}, false},
		{"slinit's own", ExecParams{RunnerPath: runner, RunAsUID: uid - 1}, false},
		{"no runner", ExecParams{RunAsUID: uid}, false},
		{"root of its user namespace", ExecParams{RunnerPath: runner, RunAsUID: uid, Cloneflags: syscall.CLONE_NEWUSER,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: int(uid) - 1, Size: 1}}}, true},
		{"not root of it", ExecParams{RunnerPath: runner, RunAsUID: uid, Cloneflags: syscall.CLONE_NEWUSER,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: 100000, Size: 65536}}}, false},
	} {
		if got := runAsNeedsRunner(tc.p); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}

	// The file at the path may change under a running slinit.
	var warned []string
	p := ExecParams{RunnerPath: runner, RunAsUID: uid, Warn: func(m string) { warned = append(warned, m) }}
	fakeRunner(t, filepath.Join(filepath.Dir(runner), "old"), false)
	for _, step := range []struct {
		name  string
		do    func() error
		want  bool
		warns int
	}{
		{"an older one", func() error { return os.Rename(filepath.Join(filepath.Dir(runner), "old"), runner) }, false, 1},
		{"the same older one", func() error { return nil }, false, 1},
		{"this version again", func() error { fakeRunner(t, runner+".new", true); return os.Rename(runner+".new", runner) }, true, 1},
		{"not executable", func() error { return os.Chmod(runner, 0o644) }, false, 2},
		{"executable again", func() error { return os.Chmod(runner, 0o755) }, true, 2},
		{"gone", func() error { return os.Remove(runner) }, false, 3},
	} {
		if err := step.do(); err != nil {
			t.Fatal(err)
		}
		if got := runAsNeedsRunner(p); got != step.want || len(warned) != step.warns {
			t.Errorf("%s: %v with warnings %q, want %v with %d", step.name, got, warned, step.want, step.warns)
		}
	}
}

func TestRunnerHasRoom(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		name     string
		files    map[string]string // below the root
		settings []CgroupSetting
		starting int64
		want     bool
	}{
		{"no limits", map[string]string{"a/b/pids.max": "max\n", "a/b/memory.max": "max\n"}, nil, 0, true},
		{"pids to be set", nil, []CgroupSetting{{File: "pids.max", Value: "15"}}, 0, false},
		{"pids enough", nil, []CgroupSetting{{File: "pids.max", Value: "16"}}, 0, true},
		{"pids of the slice", map[string]string{"a/pids.max": "4\n"}, nil, 0, false},
		{"pids of the root, a container's", map[string]string{"pids.max": "4\n"}, nil, 0, false},
		{"pids in use", map[string]string{"a/b/pids.max": "30\n", "a/b/pids.current": "15\n"}, nil, 0, false},
		{"pids in use, enough left", map[string]string{"a/b/pids.max": "30\n", "a/b/pids.current": "14\n"}, nil, 0, true},
		{"pids for runners under way", map[string]string{"a/pids.max": "30\n"}, nil, 2, false},
		{"memory with a suffix", nil, []CgroupSetting{{File: "memory.max", Value: "8M"}}, 0, false},
		{"memory with a small suffix", nil, []CgroupSetting{{File: "memory.high", Value: "8192k"}}, 0, false},
		{"memory enough", nil, []CgroupSetting{{File: "memory.max", Value: "1G"}}, 0, true},
		{"memory of the slice", map[string]string{"a/memory.high": strconv.Itoa(6 * mib)}, nil, 0, false},
		{"memory in use", map[string]string{"a/memory.max": strconv.Itoa(64 * mib), "a/memory.current": strconv.Itoa(60 * mib)}, nil, 0, false},
		{"memory in use by cached files", map[string]string{"a/memory.max": strconv.Itoa(64 * mib), "a/memory.current": strconv.Itoa(60 * mib),
			"a/memory.stat": "anon 1\ninactive_file " + strconv.Itoa(20*mib) + "\nactive_file " + strconv.Itoa(20*mib) + "\n"}, nil, 0, true},
		{"memory for runners under way", map[string]string{"a/memory.max": strconv.Itoa(40 * mib)}, nil, 2, false},
		{"a limit to be raised", map[string]string{"a/b/pids.max": "4\n"}, []CgroupSetting{{File: "pids.max", Value: "max"}}, 0, true},
		{"a setting the kernel refuses", map[string]string{"a/b/pids.max": "4\n"}, []CgroupSetting{{File: "pids.max", Value: "x"}}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := emptyCgroups(t)
			dir := filepath.Join(root, "a/b")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for f, v := range tc.files {
				writeText(t, filepath.Join(root, f), v)
			}
			runnersStarting.Add(tc.starting)
			defer runnersStarting.Add(-tc.starting)
			if got := runnerHasRoom(ExecParams{CgroupPath: dir, CgroupSettings: tc.settings}); got != tc.want {
				t.Errorf("%v, want %v", got, tc.want)
			}
		})
	}
	if n := runnersStarting.Load(); n != 0 {
		t.Errorf("%d runners counted as starting after the tests before", n)
	}
}

// With a runner that does not report, or none any more, a service still
// runs, is said to run, and sees nothing of slinit's.
func TestRunAsWithAnotherRunner(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	dir := openDir(t)
	for name, runner := range map[string]string{
		"an older runner": fakeRunner(t, filepath.Join(dir, "old"), false),
		"no runner":       filepath.Join(dir, "gone"),
	} {
		t.Run(name, func(t *testing.T) {
			out, err := os.Create(filepath.Join(t.TempDir(), "out"))
			if err != nil {
				t.Fatal(err)
			}
			defer out.Close()
			p := ExecParams{Command: []string{"/bin/sh", "-c", `id -u; env | grep -c SLINIT_RUNNER; ls /proc/self/fd | wc -l; exec sleep 1000`},
				RunAsUID: 1, RunAsGID: 1, RunnerPath: runner, OutputPipe: out, Running: make(chan bool, 1)}
			pid, exit, err := StartProcess(p)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = syscall.Kill(pid, syscall.SIGKILL); <-exit }()
			select {
			case <-p.Running:
			case <-time.After(heldAfter):
				t.Error("never reported as running")
			}
			var got []string
			for end := time.Now().Add(heldAfter); len(got) < 3 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				b, _ := os.ReadFile(out.Name())
				got = strings.Fields(string(b))
			}
			if want := []string{"1", "0", "4"}; !slices.Equal(got, want) {
				t.Errorf("uid, variables of slinit-runner and descriptors %q, want %q", got, want)
			}

			SetAdhocRunner(runner)
			defer SetAdhocRunner("")
			cmd := exec.Command("/bin/sh", "-c", `[ $(id -u) = 1 ] && ! env | grep SLINIT_RUNNER`)
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1, Gid: 1}}
			if err := RunAdhoc(cmd); err != nil {
				t.Errorf("RunAdhoc: %v", err)
			}
		})
	}
}

// A read of the runner that fails once does not count for the next start.
func TestRunnerUnreadableOnce(t *testing.T) {
	path := fakeRunner(t, filepath.Join(t.TempDir(), "slinit-runner"), true)
	defer func(f func(string) (io.ReadCloser, error)) { openRunner = f }(openRunner)
	open := openRunner
	openRunner = func(string) (io.ReadCloser, error) { return nil, syscall.EMFILE }
	if r := lookAtRunner(path); r.reports || r.unread == nil {
		t.Fatalf("read failed: reports %v, unread %v", r.reports, r.unread)
	}
	openRunner = open
	if r := lookAtRunner(path); !r.reports {
		t.Error("the runner can be read again and is still not used")
	}
}

// The runner is read in parts: a word is found wherever it lies, across two
// of them too, and one that is not there is not.
func TestRunnerKnows(t *testing.T) {
	defer func(f func(string) (io.ReadCloser, error)) { openRunner = f }(openRunner)
	const part = 64 << 10
	word, absent := "SLINIT_A_WORD", "SLINIT_NOT" // word is the longest: what is kept of a part just does for it
	for _, size := range []int{0, 5, part - 1, part, part + 1, 3*part + 7} {
		for _, at := range []int{0, 1, part - len(word), part - len(word) + 1, part - 1, part, part + 1, 2*part - 5, size - len(word)} {
			if at < 0 || at+len(word) > size {
				continue
			}
			b := bytes.Repeat([]byte("S"), size)
			copy(b[at:], word)
			for name, r := range map[string]io.Reader{"whole": bytes.NewReader(b), "one byte": iotest.OneByteReader(bytes.NewReader(b))} {
				openRunner = func(string) (io.ReadCloser, error) { return io.NopCloser(r), nil }
				got, err := runnerKnows("x", absent, word)
				if err != nil || got[0] || !got[1] {
					t.Errorf("size %d, word at %d, %s: %v, %v", size, at, name, got, err)
				}
			}
		}
		openRunner = func(string) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("S"), size))), nil
		}
		if got, err := runnerKnows("x", word); err != nil || got[0] {
			t.Errorf("size %d, without the word: %v, %v", size, got, err)
		}
	}
	openRunner = func(string) (io.ReadCloser, error) { return io.NopCloser(iotest.ErrReader(syscall.EIO)), nil }
	if _, err := runnerKnows("x", word); err != syscall.EIO {
		t.Errorf("a read that fails: %v", err)
	}
}
