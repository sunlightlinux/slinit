// openrc_depend.go extracts the OpenRC-style `depend()` block from an
// init.d script. Unlike LSB scripts — whose deps live in the
// `### BEGIN INIT INFO ###` comment header — OpenRC scripts declare
// dependencies inside a shell function that may run arbitrary logic
// (see `netmount` which shells out to `fstabinfo` mid-body).
//
// A regex scan would miss those conditional branches, so we execute
// the function: internal/openrcrun sources the script, after the
// configuration files it reads under OpenRC, with every
// depend-directive (need/use/want/after/before/provide/keyword)
// printing one "KIND NAME" line per name. Lines of any other kind, such
// as status text printed at source-time, are ignored.
package config

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/openrcrun"
	"github.com/sunlightlinux/slinit/pkg/process"
	"golang.org/x/sys/unix"
)

// OpenRCDepend is the parsed shape of a `depend()` function.
type OpenRCDepend struct {
	Need    []string // hard deps
	Use     []string // soft: start if present, don't fail if absent
	Want    []string // soft: same effect, modern spelling
	After   []string // ordering only, no dep
	Before  []string // ordering only, no dep
	Provide []string // virtual names we advertise
	Keyword []string // contexts we opt out of ("-docker", "-lxc", …)
}

// HasAny reports whether the parsed block yielded any directive at
// all. Used by the initd loader to decide between LSB and OpenRC
// parse results when both might be present.
func (d *OpenRCDepend) HasAny() bool {
	if d == nil {
		return false
	}
	return len(d.Need)+len(d.Use)+len(d.Want)+
		len(d.After)+len(d.Before)+len(d.Provide)+len(d.Keyword) > 0
}

// dependParseTimeout caps the sandbox at a small budget. Real scripts
// return within a few milliseconds; anything longer is almost always
// an accidental infinite loop and would stall the loader otherwise.
const dependParseTimeout = 2 * time.Second

// dependCacheTime is how long what a script printed is believed while it
// and its configuration are unchanged: depend can look at other things
// (/etc/fstab), so not for ever.
const dependCacheTime = time.Minute

// dependParseGrace and runDependParse are variables for the tests.
var (
	dependParseGrace = 500 * time.Millisecond // of a shell stuck in the kernel
	runDependParse   = process.RunAdhoc
)

// dependCache remembers what depend printed, or how it failed, per script.
// One load asks for the same script several times: as itself, as what
// provides a name another needs, for its keywords.
var dependCache = struct {
	sync.Mutex
	entries map[string]*dependEntry
}{entries: map[string]*dependEntry{}}

type dependEntry struct {
	files string // the state of the files it was read from
	when  time.Time
	done  chan struct{} // closed when dep and err are there
	dep   *OpenRCDepend
	err   error
	had   time.Duration // the time it was given
}

// ParseOpenRCDepend executes the sandbox with scriptPath as the
// script under analysis. Errors from the shell itself are non-fatal
// as long as at least one directive line was emitted — partial parses
// are more useful than none for a best-effort init.d compat path.
func ParseOpenRCDepend(scriptPath string) (*OpenRCDepend, error) {
	return parseOpenRCDepend(context.Background(), scriptPath)
}

func parseOpenRCDepend(ctx context.Context, scriptPath string) (*OpenRCDepend, error) {
	ctx, cancel := context.WithTimeout(ctx, dependParseTimeout)
	defer cancel()
	return cachedDepend(ctx, scriptPath)
}

// errScriptsStopped is for a script that was not run, or was stopped, as
// slinit is shutting down (StopScripts).
var errScriptsStopped = errors.New("dependencies not read: slinit is shutting down")

// cachedDepend is parseDepend, once for a script. One that failed is tried
// again for a caller that has more time for it.
func cachedDepend(ctx context.Context, path string) (*OpenRCDepend, error) {
	deadline, _ := ctx.Deadline()
	have := time.Until(deadline)
	files := dependFiles(path)
	dependCache.Lock()
	e := dependCache.entries[path]
	if e != nil && e.files == files && time.Since(e.when) < dependCacheTime {
		dependCache.Unlock()
		<-e.done // bounded as our own run is
		if e.err == nil || have <= e.had+200*time.Millisecond {
			return e.dep, e.err
		}
		dependCache.Lock()
	}
	if ctx.Err() == context.Canceled {
		dependCache.Unlock()
		return nil, errScriptsStopped
	}
	if have <= 0 {
		dependCache.Unlock()
		return nil, fmt.Errorf("openrc depend() of %s not read: out of time", path)
	}
	e = &dependEntry{files: files, when: time.Now(), done: make(chan struct{}), had: have}
	dependCache.entries[path] = e
	dependCache.Unlock()
	e.dep, e.err = parseDepend(ctx, path)
	if ctx.Err() == context.Canceled && e.err != nil {
		e.err = errScriptsStopped
	}
	close(e.done)
	if ctx.Err() == context.DeadlineExceeded {
		fmt.Fprintf(os.Stderr, "slinit: %s: reading its dependencies did not end in %v and was stopped\n", path, have.Round(100*time.Millisecond))
	}
	return e.dep, e.err
}

func forgetDepend(path string) {
	dependCache.Lock()
	defer dependCache.Unlock()
	delete(dependCache.entries, path)
}

// dependFiles is the state of the script and of what openrcrun reads
// before it.
func dependFiles(path string) string {
	name := filepath.Base(path)
	prefix, _, _ := strings.Cut(name, ".")
	var b strings.Builder
	// The files of rc.conf.d by name: writing to one leaves the directory's
	// own times as they are.
	more, _ := filepath.Glob(filepath.Join(openrcRCConf+".d", "*.conf"))
	for _, f := range append([]string{path, openrcRCConf,
		filepath.Join(openrcConfDDir, prefix), filepath.Join(openrcConfDDir, prefix+".default"),
		filepath.Join(openrcConfDDir, name), filepath.Join(openrcConfDDir, name+".default")}, more...) {
		var st unix.Stat_t
		if err := unix.Stat(f, &st); err != nil {
			b.WriteString("-;")
			continue
		}
		// Inode and ctime, as cp -p and mv keep the time of the file they put
		// in place of another.
		fmt.Fprintf(&b, "%s %d:%d %d %d %d;", f, st.Dev, st.Ino, st.Size, unix.TimespecToNsec(st.Mtim), unix.TimespecToNsec(st.Ctim))
	}
	return b.String()
}

func parseDepend(ctx context.Context, scriptPath string) (*OpenRCDepend, error) {
	// Use an absolute path so this works when slinit runs as PID 1
	// with an empty or minimal PATH — exec.LookPath("sh") returns
	// nothing there and the whole parse silently degrades to
	// "no deps" without an obvious symptom in production.
	argv := openrcrun.Command(resolveShell(), openrcRCConf, openrcConfDDir, scriptPath, openrcrun.ActionDepend)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Detach from any env vars the parent has bound: the script sees
	// only what openrcrun and its configuration files set.
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	// What the script starts goes with it, and is not waited for.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	killGroup := func() error {
		if syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return nil
	}
	cmd.Cancel = func() error {
		defer crashguard.Guard("config.depend cancel")
		return killGroup()
	}
	cmd.WaitDelay = 100 * time.Millisecond

	run := runDependParse // read here: the run may outlive the wait
	err := process.UntilKilled(ctx, dependParseGrace, func() error { return run(cmd) })
	if errors.Is(err, process.ErrUnkillable) {
		// Not with its output, which it may still write to.
		return nil, fmt.Errorf("openrc depend() parse: %w", err)
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		// It ended, and left something behind that holds its output: a
		// member of the group, whose number is therefore still its own.
		_ = killGroup()
		err = nil
	}
	// A non-zero exit is fine if the script errored after emitting
	// some lines; report the error only when there's nothing to
	// return.
	dep := parseDependOutput(stdout.String())
	if err != nil && (!dep.HasAny() || ctx.Err() == context.Canceled) {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("openrc depend() parse timed out: %s", strings.TrimSpace(stderr.String()))
		}
		return nil, fmt.Errorf("openrc depend() parse: %w: %s", err,
			strings.TrimSpace(stderr.String()))
	}
	return dep, nil
}

// parseDependOutput turns "KIND ARG\n" lines into an OpenRCDepend.
// Order-preserving with per-kind dedup so a script that calls
// `after clock` twice yields "clock" once.
func parseDependOutput(text string) *OpenRCDepend {
	dep := &OpenRCDepend{}
	seen := map[string]struct{}{}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		space := strings.IndexByte(line, ' ')
		if space <= 0 {
			continue
		}
		kind := line[:space]
		arg := strings.TrimSpace(line[space+1:])
		if arg == "" {
			continue
		}
		key := kind + "\x00" + arg
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		switch kind {
		case "need":
			dep.Need = append(dep.Need, arg)
		case "use":
			dep.Use = append(dep.Use, arg)
		case "want":
			dep.Want = append(dep.Want, arg)
		case "after":
			dep.After = append(dep.After, arg)
		case "before":
			dep.Before = append(dep.Before, arg)
		case "provide":
			dep.Provide = append(dep.Provide, arg)
		case "keyword":
			dep.Keyword = append(dep.Keyword, arg)
		}
	}
	return dep.dropNegated()
}

// dropNegated applies the "!name" of OpenRC, which takes a dependency
// back: rc_need="!net" in conf.d undoes the script's own "need net". A
// keyword's "!" means something else and stays.
func (d *OpenRCDepend) dropNegated() *OpenRCDepend {
	for _, l := range []*[]string{&d.Need, &d.Use, &d.Want, &d.After, &d.Before, &d.Provide} {
		gone := map[string]bool{}
		for _, n := range *l {
			if after, ok := strings.CutPrefix(n, "!"); ok {
				gone[n], gone[after] = true, true
			}
		}
		if len(gone) > 0 {
			*l = slices.DeleteFunc(*l, func(n string) bool { return gone[n] })
		}
	}
	return d
}

// resolveShell picks the sh binary to run the sandbox with. Falls
// through /bin/sh → /usr/bin/sh → PATH lookup → literal "sh" (which
// then errors out with a clear message downstream). Absolute paths
// come first because slinit at PID 1 boot time has an empty PATH.
func resolveShell() string {
	for _, p := range []string{"/bin/sh", "/usr/bin/sh"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("sh"); err == nil {
		return p
	}
	return "sh"
}

// LooksLikeOpenRCScript returns true when the first shebang line
// names openrc-run (the OpenRC script interpreter). Used by the
// initd loader to skip the OpenRC parse for plain sysvinit / LSB
// scripts that couldn't possibly define depend().
func LooksLikeOpenRCScript(header string) bool {
	// Only the first line matters. Trim whitespace after `#!` so
	// `#!/sbin/openrc-run` and `#! /sbin/openrc-run` both match.
	if !strings.HasPrefix(header, "#!") {
		return false
	}
	line := header[2:]
	if idx := strings.IndexByte(line, '\n'); idx >= 0 {
		line = line[:idx]
	}
	line = strings.TrimSpace(line)
	return strings.HasSuffix(line, "/openrc-run") ||
		strings.HasSuffix(line, "openrc-run")
}
