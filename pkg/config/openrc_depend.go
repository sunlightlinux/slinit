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
	"slices"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/internal/openrcrun"
	"github.com/sunlightlinux/slinit/pkg/process"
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

// dependParseGrace and runDependParse are variables for the tests.
var (
	dependParseGrace = process.KilledChildGrace
	runDependParse   = process.RunAdhoc
)

// ParseOpenRCDepend executes the sandbox with scriptPath as the
// script under analysis. Errors from the shell itself are non-fatal
// as long as at least one directive line was emitted — partial parses
// are more useful than none for a best-effort init.d compat path.
func ParseOpenRCDepend(scriptPath string) (*OpenRCDepend, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dependParseTimeout)
	defer cancel()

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

	run := runDependParse // read here: the run may outlive the wait
	err := process.UntilKilled(ctx, dependParseGrace, func() error { return run(cmd) })
	if errors.Is(err, process.ErrUnkillable) {
		// Not with its output, which it may still write to.
		return nil, fmt.Errorf("openrc depend() parse, after %s: %w", dependParseTimeout, err)
	}
	// A non-zero exit is fine if the script errored after emitting
	// some lines; report the error only when there's nothing to
	// return.
	dep := parseDependOutput(stdout.String())
	if err != nil && !dep.HasAny() {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("openrc depend() parse timed out after %s: %s",
				dependParseTimeout, strings.TrimSpace(stderr.String()))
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
