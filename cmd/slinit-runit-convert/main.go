// slinit-runit-convert converts a runit service directory
// (`/etc/sv/<name>/`) into a slinit service file (dinit-compatible
// text format). Accelerates the runit → slinit migration path
// without hand-editing dozens of service files.
//
// Handles the void-linux convention (which extends bare runit with a
// sourced `conf` file) and chpst's 25 flags. Emits warnings on
// stderr for anything that can't be mapped 1:1 so the operator
// knows what to hand-check.
//
// Usage:
//
//	slinit-runit-convert /etc/sv/nginx > /etc/slinit.d/nginx
//	slinit-runit-convert --output-dir=/etc/slinit.d /etc/sv/*
//	slinit-runit-convert --dry-run --verbose /etc/sv/postgres
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/sunlightlinux/slinit/internal/atomicfile"
)

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-runit-convert version %s\n", version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--with-sv" {
		runWithSV(os.Args[2:])
	}
	var (
		outputDir string
		dryRun    bool
		verbose   bool
		enableMap bool
	)
	flag.StringVar(&outputDir, "output-dir", "", "batch mode: write one slinit file per input into DIR (default: stdout single file)")
	flag.BoolVar(&dryRun, "dry-run", false, "print what would be written without touching the filesystem")
	flag.BoolVar(&verbose, "verbose", false, "also print conversion notes to stderr (warnings are always printed)")
	flag.BoolVar(&enableMap, "enable-map", false, "check /var/service/<name> symlink and suggest `slinitctl enable` for enabled runit svcs")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, `slinit-runit-convert — port a runit service directory to a slinit service file

Usage:
  slinit-runit-convert [flags] <runit-sv-dir> [runit-sv-dir ...]

Single input mode (default):
  slinit-runit-convert /etc/sv/nginx > /etc/slinit.d/nginx

Batch mode (--output-dir):
  slinit-runit-convert --output-dir=/etc/slinit.d /etc/sv/*

Flags:
`)
		flag.PrintDefaults()
	}
	flag.Parse()

	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(1)
	}

	inputs := flag.Args()
	if outputDir == "" && len(inputs) > 1 {
		fmt.Fprintln(os.Stderr, "slinit-runit-convert: multiple inputs require --output-dir")
		os.Exit(1)
	}

	if outputDir != "" && !dryRun {
		if err := os.MkdirAll(outputDir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-runit-convert: create output dir: %v\n", err)
			os.Exit(1)
		}
	}

	enabledHints := []string{}
	var hadErrors bool
	for _, in := range inputs {
		cfg, warns, err := convertService(in)
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit-runit-convert: %s: %v\n", in, err)
			hadErrors = true
			continue
		}

		name := filepath.Base(strings.TrimRight(in, "/"))

		// Assemble every file this conversion produces: the primary
		// plus (optionally) a `<name>-log` companion sourced from
		// runit's log/ subdir.
		type out struct {
			name string
			buf  *bytes.Buffer
		}
		var outputs []out
		primary := new(bytes.Buffer)
		emitSlinitFile(primary, cfg)
		outputs = append(outputs, out{name, primary})
		if cfg.logChild != nil {
			logBuf := new(bytes.Buffer)
			emitSlinitFile(logBuf, cfg.logChild)
			outputs = append(outputs, out{cfg.logChild.svcName, logBuf})
		}

		if outputDir == "" {
			for i, o := range outputs {
				if i > 0 {
					fmt.Fprintf(os.Stdout, "\n# --- %s ---\n", o.name)
				}
				os.Stdout.Write(o.buf.Bytes())
			}
		} else {
			for _, o := range outputs {
				outPath := filepath.Join(outputDir, o.name)
				if dryRun {
					fmt.Fprintf(os.Stderr, "--- would write %s ---\n", outPath)
					os.Stderr.Write(o.buf.Bytes())
				} else {
					if err := atomicfile.Write(outPath, o.buf.Bytes(), 0o644, true); err != nil {
						fmt.Fprintf(os.Stderr, "slinit-runit-convert: write %s: %v\n", outPath, err)
						hadErrors = true
					}
				}
			}
		}

		// WARN is printed always, as slinit-immortal-convert does; NOTE
		// needs --verbose. A warning that has to be asked for is not a
		// warning: a plain conversion that lost something said nothing.
		for _, w := range warns {
			if w.level == "WARN" || verbose {
				fmt.Fprintf(os.Stderr, "[%s] %s: %s\n", w.level, name, w.msg)
			}
		}

		if enableMap {
			if isRunitEnabled(name) {
				enabledHints = append(enabledHints, name)
			}
		}
	}

	if enableMap && len(enabledHints) > 0 {
		fmt.Fprintln(os.Stderr, "\n# Runit had these services enabled via /var/service/<name> symlink.")
		fmt.Fprintln(os.Stderr, "# To match on slinit, add them to your boot service graph or run:")
		for _, n := range enabledHints {
			fmt.Fprintf(os.Stderr, "slinitctl enable %s\n", n)
		}
	}

	if hadErrors {
		os.Exit(1)
	}
}

// isRunitEnabled reports whether /var/service/<name> is a symlink
// (the runit "enabled" marker on void). Silent on missing files —
// this is an advisory-only path.
func isRunitEnabled(name string) bool {
	fi, err := os.Lstat(filepath.Join("/var/service", name))
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink != 0
}

// --- Data structures for the parsed model ---

type warning struct {
	level string // "NOTE", "WARN"
	msg   string
}

// slinitConfig collects every directive we'll emit. Only fields we
// actually set are written — the emitter skips zero-values.
type slinitConfig struct {
	svcName    string
	runitDir   string // absolute path back to the original sv dir
	svcType    string // "process" (only value we ever emit today)
	command    string
	argv0      string
	runAs      string
	supGroups  []string // chpst -u user:group:group2...
	envDir     string   // chpst -e (runit envdir)
	workingDir string
	chroot     string

	newSession   bool
	closeStdin   bool
	closeStdout  bool
	closeStderr  bool
	lockFile     string
	rlimitNofile string
	rlimitCore   string
	rlimitData   string

	finishCommand string
	readyCheckCmd string
	controls      []control
	hasCheck      bool // the service directory has a check script
	hasHooks      bool // or a finish or control script
	manual        bool // `down` file present
	restart       string
	restartDelay  string
	restartLimit  string
	hookTimeout   string

	waitsFor    []string      // auto-emitted from `sv check DEP` in run script
	consumerOf  string        // set only on log-companion configs
	logChild    *slinitConfig // set on primary when log/run exists — emitted separately
	logTypePipe bool          // primary needs `log-type = pipe` when a consumer companion attaches

	comments []string // free-form comments prepended to the output
}

// --- Conversion entry point ---

func convertService(dir string) (*slinitConfig, []warning, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return nil, nil, fmt.Errorf("stat %s: %w", absDir, err)
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("%s is not a directory", absDir)
	}

	runPath := filepath.Join(absDir, "run")
	runBytes, err := os.ReadFile(runPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read run: %w", err)
	}

	name := filepath.Base(absDir)
	cfg := &slinitConfig{
		svcName:  name,
		runitDir: absDir,
		svcType:  "process",
		// runsv chdir()s into the service dir before starting run/finish,
		// so scripts that reference ./conf, use ${PWD##*-} in finish
		// (agetty), etc. rely on it. Set the same default so any finish
		// or wrapped run script sees the same $PWD. Overridden if the
		// run script itself uses `chpst -C DIR`.
		workingDir:   absDir,
		restart:      "yes", // runit default is auto-respawn
		restartDelay: "1",   // runit default respawn cooldown
		restartLimit: "0",   // and runsv never gives up
	}
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(absDir, name))
		return err == nil
	}
	controls, controlWarns := controlScripts(absDir)
	cfg.controls = controls
	cfg.hasCheck = exists("check")
	cfg.hasHooks = exists("finish") || len(controls) > 0

	var warns []warning
	warns = append(warns, analyzeRunScript(cfg, string(runBytes))...)
	warns = append(warns, superviseWarnings("run", string(runBytes))...)
	// runsv runs these itself, as root; chpst -u is for the daemon.
	asRoot := ""
	if cfg.runAs != "" {
		asRoot = "+"
	}

	// finish → finish-command, run by its own interpreter. It can use
	// runit's $1 (exit code) / $2 (signal or status byte) args. Slinit's
	// execFinishCommand appends exitCode+signalNum after the configured
	// argv, so `/bin/sh <path>` passes them on as $1/$2 — matching runit.
	if exists("finish") {
		cfg.finishCommand = asRoot + scriptCommand(filepath.Join(absDir, "finish"))
	}
	if cfg.hasHooks {
		// runsv waits for them as long as they take. slinit kills them after
		// five seconds by default, before a `sv check` gives up.
		cfg.hookTimeout = "60"
	}
	for _, name := range []string{"finish", "check"} {
		if b, err := os.ReadFile(filepath.Join(absDir, name)); err == nil {
			warns = append(warns, svWarnings(name, string(b))...)
			warns = append(warns, superviseWarnings(name, string(b))...)
		}
	}

	// check → ready-check-command, the same way. Slinit polls the
	// command periodically; exit 0 means ready (runit convention).
	if _, err := os.Stat(filepath.Join(absDir, "check")); err == nil {
		cfg.readyCheckCmd = scriptCommand(filepath.Join(absDir, "check"))
	}

	// down (any file, touched) → manual = yes
	if _, err := os.Stat(filepath.Join(absDir, "down")); err == nil {
		cfg.manual = true
	}

	// chpst runs from the svdir (runsv chdirs there), so a relative
	// `chpst -e ./env` names a directory inside it. slinit resolves
	// env-dir against its own cwd, not working-dir — anchor it.
	if cfg.envDir != "" && !filepath.IsAbs(cfg.envDir) {
		cfg.envDir = filepath.Join(absDir, cfg.envDir)
	}

	// log/run → companion `<name>-log` service. Recursively convert
	// the log subdirectory (which is itself a valid sv dir with its
	// own run/finish/conf), then wire it as consumer-of=<name>. Slinit
	// splices the primary's stdout into the log consumer's stdin.
	if _, err := os.Stat(filepath.Join(absDir, "log", "run")); err == nil {
		logCfg, logWarns, err := convertService(filepath.Join(absDir, "log"))
		if err != nil {
			warns = append(warns, warning{"WARN", fmt.Sprintf(
				"log/run present but conversion failed: %v — wire manually",
				err)})
		} else {
			logCfg.svcName = name + "-log"
			// runsv starts the log service before the service. Nothing else
			// starts it, and with nobody reading the pipe the daemon blocks
			// when it is full. A stop sends both a SIGTERM together; the
			// pipe stays, so what the daemon still says is there for the
			// next run of the log service.
			//
			// With log/down runsv leaves the log service down and starts
			// the service. A wait for one that is manual would not end.
			if logCfg.manual {
				warns = append(warns, warning{"WARN", "log/down: " + logCfg.svcName + " is not started with the service, " +
					"and until somebody starts it the service stops at a full pipe, as under runit"})
			} else {
				cfg.waitsFor = append(cfg.waitsFor, logCfg.svcName)
			}
			// runsv runs neither for the log service.
			if logCfg.finishCommand != "" || len(logCfg.controls) > 0 {
				warns = append(warns, warning{"NOTE", "log/finish and log/control not mapped: runsv does not run them"})
				logCfg.finishCommand, logCfg.controls, logCfg.hookTimeout = "", nil, ""
			}
			logCfg.consumerOf = name
			// The log service's own comments already reference the log
			// subdir path; prepend one making the parent link explicit.
			logCfg.comments = append([]string{
				fmt.Sprintf("Auto-generated companion for `%s` (runit log/run)", name),
			}, logCfg.comments...)
			cfg.logChild = logCfg
			// Slinit validates consumer-of against the producer's log
			// type: a consumer only attaches when the producer declares
			// `log-type = pipe`. Set it now so both files round-trip
			// through slinit-check cleanly.
			cfg.logTypePipe = true
			for _, w := range logWarns {
				warns = append(warns, warning{w.level, "log/" + w.msg})
			}
		}
	}

	// Resolve bare commands via PATH. Slinit's exec path is bare
	// execve — no PATH search — so a runit `chpst -u nobody daemon`
	// with just "daemon" would fail with ENOENT at start. If we can
	// resolve on the host running the converter, rewrite to absolute;
	// otherwise leave alone and let slinit-check warn.
	cfg.command = resolveBareCommand(cfg.command)

	for i := range cfg.controls {
		cfg.controls[i].command = asRoot + cfg.controls[i].command
	}
	warns = append(warns, controlWarns...)

	// Prepend a provenance comment.
	cfg.comments = append([]string{
		fmt.Sprintf("Converted from runit service dir: %s", absDir),
		"Review the notes above before enabling.",
	}, cfg.comments...)

	return cfg, warns, nil
}

// --- run script analyzer ---

// analyzeRunScript scans the shell script line-by-line to find the
// last `exec` line (the daemon starter) and any conf-sourcing or
// `sv check` calls. Anything it can't confidently extract falls back
// to a safe `/bin/sh <sv-dir>/run` invocation so the runit dir stays
// authoritative.
func analyzeRunScript(cfg *slinitConfig, script string) []warning {
	var warns []warning
	var lastExec string
	var sawComplexLogic bool

	if isBinary(script) {
		// A link to a program: runsv executes ./run, whatever it is.
		cfg.command = joinCommand([]string{filepath.Join(cfg.runitDir, "run")})
		return []warning{{"NOTE", "run is a program and not a script — it is the command"}}
	}

	checks, inBlock, otherSV := svChecks(script)
	if otherSV != "" {
		if w := svWarnings("run", script); len(w) > 0 {
			warns = append(warns, w...)
		} else {
			warns = append(warns, warning{"NOTE", fmt.Sprintf(
				"the script calls sv in %q — run with an sv that asks slinitctl", otherSV)})
		}
	}
	// A script that also checks the service it is in is one several
	// services run, and picks by name what to check.
	shared := false
	for _, raw := range strings.Split(script, "\n") {
		if f := strings.Fields(raw); len(f) >= 3 && f[0] == "sv" && f[1] == "check" && f[2] == cfg.svcName {
			shared = true
		}
	}
	wrapped := func() string {
		if len(checks) > 0 && otherSV == "" {
			if c := withoutChecks(script, filepath.Join(cfg.runitDir, "run")); c != "" {
				return c
			}
			for i := range warns {
				warns[i].msg = strings.TrimSuffix(warns[i].msg, checkLeftOut)
			}
			warns = append(warns, warning{"WARN", fmt.Sprintf(
				"the script is one for %s and keeps its `sv check`, which nothing answers under slinit — edit the script",
				wrapName(script))})
		}
		return interpreterCommand(script, filepath.Join(cfg.runitDir, "run"))
	}

	for n, raw := range strings.Split(script, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// `[ -r conf ] && . ./conf` with no conf there does nothing. One
		// that exists is shell code, read by the shell that runs the
		// script: as an env-file its `if` lines were errors, and what
		// it assigns in one branch was set for every service.
		if confRe.MatchString(line) {
			if _, err := os.Stat(filepath.Join(cfg.runitDir, "conf")); os.IsNotExist(err) {
				continue
			}
		}
		// Detect `sv check DEP` — this is runit's ordering primitive.
		// Emit as slinit `waits-for: DEP` (semantically stronger:
		// waits for the dep to reach STARTED rather than just have a
		// running run script). The check itself has to go: nothing
		// answers sv under slinit, so `|| exit 1` ended every start.
		// One that is not plainly unconditional stays, with a warning.
		if deps := checks[n]; len(deps) > 0 {
			for _, dep := range deps {
				cfg.waitsFor = append(cfg.waitsFor, dep)
				warns = append(warns, warning{"NOTE", fmt.Sprintf(
					"`sv check %s` → `waits-for: %s`%s", dep, dep, checkLeftOut)})
			}
			continue
		}
		if fields := strings.Fields(line); len(fields) >= 3 && fields[0] == "sv" && fields[1] == "check" &&
			svNameRe.MatchString(fields[2]) {
			// A service that waits for itself does not load. In a
			// shared script a check in an if or case may be for
			// another of its services: the sv of --with-sv asks then.
			switch dep := fields[2]; {
			case dep == cfg.svcName:
				warns = append(warns, warning{"NOTE", fmt.Sprintf(
					"`sv check %s` names the service itself: no `waits-for`", dep)})
			case inBlock[n] && shared:
				warns = append(warns, warning{"WARN", fmt.Sprintf(
					"`sv check %s` is in a script shared between services: no `waits-for: %s` written — add it if the service needs %s", dep, dep, dep)})
			default:
				cfg.waitsFor = append(cfg.waitsFor, dep)
				warns = append(warns, warning{"NOTE", fmt.Sprintf(
					"`sv check %s` → auto-emitted `waits-for: %s`", dep, dep)})
			}
			sawComplexLogic = true
			continue
		}
		// `exec 2>&1` — stderr merge into stdout. Slinit already
		// treats the child stdout/stderr as one stream, so this is
		// a no-op for us. Skip silently.
		if line == "exec 2>&1" {
			continue
		}
		// Remember the last exec line — that's the daemon launcher.
		if strings.HasPrefix(line, "exec ") {
			lastExec = stripShellComment(strings.TrimPrefix(line, "exec "))
			continue
		}
		// Any other non-trivial line means the run script does real
		// work before exec (loops, conditionals, external commands).
		// Note it and fall back to /bin/sh wrapping later.
		sawComplexLogic = true
	}

	if lastExec == "" {
		// No exec line at all — the run script IS the daemon (it
		// runs to completion). Wrap it.
		cfg.command = wrapped()
		warns = append(warns, warning{"NOTE", "no `exec` line in run — wrapped as " + wrapName(script) + " invocation"})
		return warns
	}

	if sawComplexLogic {
		// Shell setup before exec means we can't safely extract
		// just the daemon — the setup matters.
		cfg.command = wrapped()
		warns = append(warns, warning{"NOTE", "run script has setup logic before exec — wrapped as " + wrapName(script) + " invocation"})
		return warns
	}

	// Shell metachars in the exec line mean we can't safely fork+exec
	// the extracted args — slinit invokes command via execve, not
	// through a shell, so `$VAR` (which slinit further pre-expands at
	// parse time, dropping it), `>redirect`, `|pipe`, `&background`,
	// `$(subshell)`, backticks all lose their meaning. Fall back to
	// wrapping so the original run script keeps working as-is.
	if hasShellMetachars(lastExec) {
		cfg.command = wrapped()
		warns = append(warns, warning{"NOTE", "exec line uses shell metachars ($VAR, >, |, `…`, etc.) — wrapped as " + wrapName(script) + " invocation to preserve semantics"})
		return warns
	}

	// Simple case: the exec line is either `DAEMON args` or
	// `chpst FLAGS DAEMON args`. Try to peel chpst.
	fields := shellFields(lastExec)
	if len(fields) > 0 && filepath.Base(fields[0]) == "chpst" {
		direct := *cfg
		chpstWarns := parseChpst(&direct, fields[1:])
		// chpst is for the daemon alone; run-as is the check's user too,
		// and working-dir the directory of every script.
		if cfg.hasCheck && direct.runAs != "" ||
			(cfg.hasCheck || cfg.hasHooks) && direct.workingDir != cfg.workingDir {
			cfg.command = wrapped()
			return append(warns, warning{"NOTE", "chpst -u or -C would apply to the check, finish or control " +
				"script as well — wrapped as " + wrapName(script) + " invocation, which keeps chpst"})
		}
		*cfg = direct
		warns = append(warns, chpstWarns...)
	} else {
		// Written back from the words, not copied: slinit's command
		// parser does not read shell quoting, so 'a\b' kept as written
		// reached the daemon as ab.
		cfg.command = joinCommand(fields)
	}
	return warns
}

// resolveBareCommand rewrites the first word of s to an absolute path
// via PATH lookup, if that word is a bare name (no leading /). If the
// binary isn't in PATH the original string is returned unchanged — the
// operator can install it later and the config still lints (a slinit
// warning, not an error).
func resolveBareCommand(s string) string {
	if s == "" || strings.HasPrefix(s, "/") {
		return s
	}
	fields := shellFields(s)
	if len(fields) == 0 || strings.Contains(fields[0], "/") {
		return s
	}
	abs, err := exec.LookPath(fields[0])
	if err != nil {
		return s
	}
	fields[0] = abs
	return joinCommand(fields)
}

// joinCommand writes argv back as a slinit command line. A word with a
// blank (any of Unicode: slinit splits at each), a quote or a backslash in
// it is double-quoted, escaping " and \, which slinit's command parser
// reads back as the same one word;
// joined with bare spaces, `touch "/tmp/a b"` ran touch with two
// arguments.
func joinCommand(fields []string) string {
	out := make([]string, len(fields))
	for i, f := range fields {
		// slinit expands $VAR in a command when it loads the file.
		f = strings.ReplaceAll(f, "$", "$$")
		if f == "" || strings.ContainsAny(f, "\"'\\") || strings.ContainsFunc(f, unicode.IsSpace) {
			f = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(f) + `"`
		}
		out[i] = f
	}
	return strings.Join(out, " ")
}

// interpreter reads the "#!" line of a script as the kernel does: the
// program, and all that follows it as one argument. A script without
// one, or with a program that is no absolute path, is given to /bin/sh.
func interpreter(script string) []string {
	first, _, _ := strings.Cut(script, "\n")
	line, ok := strings.CutPrefix(first, "#!")
	line = strings.Trim(line, " \t\r")
	if !ok || !strings.HasPrefix(line, "/") {
		return []string{"/bin/sh"}
	}
	i := strings.IndexAny(line, " \t")
	if i < 0 {
		return []string{line}
	}
	return []string{line[:i], strings.TrimLeft(line[i:], " \t")}
}

// interpreterCommand is the command line that runs the script at path as
// runsv would, with the interpreter its "#!" line names: /bin/sh is not
// bash everywhere, and "#!/bin/sh -e" loses its -e when sh is given the
// path alone. The path is one word whatever it holds.
//
// A shell script that calls sv is run by this program, which gives it one.
func interpreterCommand(script, path string) string {
	if isBinary(script) {
		return joinCommand([]string{path})
	}
	if callsSV(script) && isShell(script) {
		return joinCommand([]string{self(), "--with-sv", path})
	}
	return joinCommand(append(interpreter(script), path))
}

// isBinary reports whether this is a program and not a script, as a shell
// tells: a NUL in the first line, or the ELF magic.
func isBinary(script string) bool {
	first, _, _ := strings.Cut(script, "\n")
	return strings.HasPrefix(script, "\x7fELF") || strings.Contains(first, "\x00")
}

// scriptCommand is interpreterCommand for a script not read yet. One that
// cannot be read is given to /bin/sh.
func scriptCommand(path string) string {
	b, _ := os.ReadFile(path)
	return interpreterCommand(string(b), path)
}

// wrapName is the interpreter as a note names it.
func wrapName(script string) string {
	return strings.Join(interpreter(script), " ")
}

// lit writes a path or name into a setting: slinit expands $VAR in
// most of them when it loads the file, and a $ that belongs to the name
// is written $$.
func lit(s string) string { return strings.ReplaceAll(s, "$", "$$") }

// stripShellComment cuts a trailing comment off a command line: a # at
// the start of a word, outside quotes.
func stripShellComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\' && i+1 < len(s):
			i++
		case quote == '"':
			if c == '"' {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return strings.TrimRight(s[:i], " \t")
		}
	}
	return s
}

// hasShellMetachars returns true if s contains characters that need
// a real shell to interpret correctly (variable expansion, I/O
// redirects, pipes, backgrounding, command substitution). Any of
// these mean the extracted daemon command line would misbehave when
// passed straight to execve.
//
// A file name pattern (* ? [) is one where it is not quoted: the daemon
// got the pattern itself.
func hasShellMetachars(s string) bool {
	return strings.ContainsAny(s, "$>|<&`;") || hasPattern(s)
}

func hasPattern(s string) bool {
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && quote != '\'':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '*' || c == '?' || c == '[':
			return true
		}
	}
	return false
}

var (
	// svCheckRe is the whole of a check that gates the script and does
	// nothing else: `sv check dbus >/dev/null 2>&1 || exit 1`.
	svCheckRe = regexp.MustCompile(`^sv\s+(?:-w\s*\d+\s+)?check((?:\s+[A-Za-z0-9_][A-Za-z0-9_.@+-]*)+)` +
		`(?:\s*(?:[12]?>|&>)\s*/dev/null|\s*[12]>&[12])*` +
		`\s*(?:\|\|\s*exit(?:\s+\d+)?)?\s*;?\s*(?:#.*)?$`)
	// svNameRe is a name, and not "$DEP" or a path.
	svNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@+-]*$`)
	// confRe is how Void's scripts read a conf file that may not be there.
	confRe = regexp.MustCompile(`^\[ -[efr] (?:\./)?conf \] && (?:\.|source) \./conf$`)
	// svProgramRe is an sv that the shell starts as a program: by its
	// path, or named to a program that runs another, with that program's
	// options, assignments and time between.
	svProgramRe = regexp.MustCompile(`(?:/|(?:^|[\s;&|(/])` +
		`(?:exec|command|env|nice|ionice|nohup|setsid|stdbuf|softlimit|chpst|xargs|timeout)\s+` +
		`(?:(?:-[^\s;&|]*(?:\s+[^-\s;&|<>][^\s;&|<>]*)?|[A-Za-z_]\w*=[^\s;&|]*|\d+(?:\.\d+)?[smhd]?)\s+)*)` +
		`sv\s+[-a-z]`)
	svWordRe    = regexp.MustCompile(`(?:^|[\s;&|(!{` + "`" + `/])sv\s`)
)

// svChecks finds the lines of a run script that are such a check and
// always run, by number, with the services they name. other is the first
// line that calls sv in any other way, and inBlock the lines that run
// only as an if, case, loop, function or an earlier line says.
func svChecks(script string) (checks map[int][]string, inBlock map[int]bool, other string) {
	checks, inBlock = map[int][]string{}, map[int]bool{}
	lines := strings.Split(script, "\n")
	depth, balanced := 0, !strings.Contains(script, "<<")
	continued := false
	for n, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		inBlock[n] = depth > 0 || continued
		m := svCheckRe.FindStringSubmatch(line)
		switch {
		case m != nil && depth == 0 && !continued:
			checks[n] = strings.Fields(m[1])
		case other == "" && svWordRe.MatchString(line):
			other = line
		}
		for _, w := range strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune(" \t;&|", r) }) {
			switch w {
			case "if", "case", "for", "while", "until", "select", "{", "(":
				depth++
			case "fi", "esac", "done", "}", ")":
				depth--
			}
		}
		if depth < 0 {
			balanced = false
		}
		continued = strings.HasSuffix(line, "\\") || strings.HasSuffix(line, "|") ||
			strings.HasSuffix(line, "&&") || strings.Count(line, "'")%2 != 0 || strings.Count(line, `"`)%2 != 0
	}
	if (!balanced || depth != 0) && len(checks) > 0 {
		// Not read well enough to say what is unconditional.
		for n := range lines {
			if checks[n] != nil {
				return nil, inBlock, strings.TrimSpace(lines[n])
			}
		}
	}
	return checks, inBlock, other
}

// withoutChecks is the command that runs the script at path without its
// sv checks, all of them ones svChecks found: sv does nothing in the shell
// that reads it. The script stays the one in the service directory. ""
// where it is not a shell's.
func withoutChecks(script, path string) string {
	argv := shellOf(script)
	if argv == nil {
		return ""
	}
	return joinCommand(append(argv, "-c", `sv() { :; }; . "$0"`, path))
}

// checkLeftOut ends the note about a check that no longer runs.
const checkLeftOut = ", and the check left out"

// shellOf is the interpreter of a script that sh can read, ready for more
// options, or nil. It may be named through env, with or without -S, or
// through busybox.
func shellOf(script string) []string {
	argv := interpreter(script)
	name := argv[0]
	if base := filepath.Base(name); len(argv) == 2 && (base == "env" || base == "busybox") {
		words := strings.Fields(argv[1])
		if base == "env" && words[0] == "-S" {
			words = words[1:]
		} else if len(words) > 1 {
			return nil // the kernel gives it as one word: no such program
		}
		if len(words) == 0 {
			return nil
		}
		name = words[0]
		argv = append(argv[:1], words...)
	}
	switch filepath.Base(name) {
	case "sh", "dash", "ash", "bash", "ksh", "mksh":
		// "#!/bin/sh -" ends the options; more of them follow here.
		if last := argv[len(argv)-1]; last == "-" || last == "--" {
			argv = argv[:len(argv)-1]
		}
		return argv
	}
	return nil
}

// shellFields splits a shell-ish command line on whitespace,
// respecting single/double quotes. Doesn't attempt full shell
// grammar (no variable expansion, no command substitution) — just
// enough to peel `chpst FLAGS DAEMON args` cleanly.
func shellFields(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	inWord := false // a quoted run starts a word even when it is empty
	for i := 0; i < len(s); i++ {
		c := s[i]
		// A backslash quotes the next character, except inside '...',
		// and inside "..." only before " \ $ and `.
		if c == '\\' && i+1 < len(s) && inQuote != '\'' &&
			(inQuote == 0 || strings.IndexByte("\"\\$`", s[i+1]) >= 0) {
			i++
			cur.WriteByte(s[i])
			inWord = true
			continue
		}
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			inWord = true
			continue
		}
		if c == ' ' || c == '\t' {
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
			continue
		}
		cur.WriteByte(c)
		inWord = true
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out
}

// --- chpst flag mapper ---

// parseChpst walks chpst's argv-shape flag stream. Options that take
// values may appear as either `-uUSER` or `-u USER`; we handle both.
// Unknown or currently-unmapped flags produce warnings; the daemon
// command still gets pulled out so the service can run.
func parseChpst(cfg *slinitConfig, args []string) []warning {
	var warns []warning
	i := 0
	for i < len(args) {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "--" {
			// Positional args from here onwards are the daemon.
			if a == "--" {
				i++
			}
			cfg.command = joinCommand(args[i:])
			return warns
		}
		// Flags group like getopt allows: `-P0` is -P then -0, and
		// a value-taking flag ends the group, taking the rest of it
		// (`-Pu daemon` is -P then -u daemon, `-uUSER` is -u USER).
		// Reading only the first letter dropped -0 from `-P0`.
		flag := a[1:]
		i++
		for j := 0; j < len(flag); j++ {
			flagChar := flag[j]
			var val string
			// -A joined the takesValue set in runit 2025-08 (chpst
			// commit 45b7fde). Add it here so `chpst -A 30 daemon` parses
			// as (-A 30) + daemon rather than treating "30" as the
			// command name.
			takesValue := strings.ContainsRune("uUbemdopfcrtCnlLA/", rune(flagChar))
			if takesValue {
				if j+1 < len(flag) {
					val = flag[j+1:]
				} else if i < len(args) {
					val = args[i]
					i++
				} else {
					warns = append(warns, warning{"WARN", fmt.Sprintf("chpst -%c missing value", flagChar)})
					break
				}
				j = len(flag)
			}
			switch flagChar {
			case 'u':
				// user[:group[:group...]]: the gid is the first group,
				// the groups every group listed. run-as takes user:group
				// only; a longer spec is one ResolveRunAs rejects, and the
				// service never started.
				parts := strings.Split(val, ":")
				cfg.runAs = strings.Join(parts[:min(len(parts), 2)], ":")
				cfg.supGroups = nil
				if len(parts) > 2 {
					cfg.supGroups = parts[2:]
				}
				if strings.HasPrefix(val, ":") {
					warns = append(warns, warning{"WARN", fmt.Sprintf("chpst -u %s takes numeric ids without "+
						"consulting /etc/passwd; slinit's run-as looks them up — rewrite it as user:group", val)})
				}
			case 'U':
				// Sets USER/UID/GID env vars only, not real uid. No
				// direct slinit equivalent; user can hand-craft an
				// env-file.
				warns = append(warns, warning{"WARN", fmt.Sprintf("chpst -U %s (env-only user) not mapped — set USER/UID/GID via env-file manually", val)})
			case 'b':
				cfg.argv0 = val
			case 'e':
				// runit envdir → slinit env-dir, which reads the same
				// one-file-per-variable layout (first line, NULs to
				// newlines, empty file unsets). Emitting env-file
				// pointed a KEY=VALUE reader at a directory: the read
				// failed, was only logged, and the service started
				// without the variables.
				cfg.envDir = val
			case 'm':
				cfg.rlimitData = val
				warns = append(warns, warning{"WARN", "chpst -m sets data+stack+locked+memlock; slinit rlimit-data maps only the data segment — review whether that's enough"})
			case 'd':
				cfg.rlimitData = val
			case 'o':
				cfg.rlimitNofile = val
			case 'c':
				cfg.rlimitCore = val
			case 'p', 'f', 'r', 't':
				warns = append(warns, warning{"WARN", fmt.Sprintf("chpst -%c %s not mapped (slinit lacks rlimit-%s in the config grammar)", flagChar, val, chpstFlagToRlimit(flagChar))})
			case '/':
				cfg.chroot = val
			case 'C':
				cfg.workingDir = val
			case 'n':
				warns = append(warns, warning{"WARN", fmt.Sprintf("chpst -n %s (nice level) not mapped", val)})
			case 'A':
				// runit 2025-08 (chpst commit 45b7fde) added -A N as
				// a SIGALRM timer set before newpid1. Slinit has no
				// runtime alarm primitive — `stop-timeout` is the
				// closest analogue but different semantics (deadline
				// on stop, not on the whole process lifetime). Warn
				// so the operator picks the right rewrite manually.
				warns = append(warns, warning{"WARN", fmt.Sprintf("chpst -A %s (SIGALRM timer) not mapped — slinit has no runtime alarm; consider stop-timeout if you meant a stop deadline", val)})
			case 'l', 'L':
				cfg.lockFile = val
			case 'P':
				cfg.newSession = true
			case '0':
				cfg.closeStdin = true
			case '1':
				cfg.closeStdout = true
			case '2':
				cfg.closeStderr = true
			case 'N':
				cfg.closeStdin, cfg.closeStdout, cfg.closeStderr = true, true, true
			case 'F', 'I':
				warns = append(warns, warning{"WARN", fmt.Sprintf("chpst -%c (PID namespace) not mapped — consider slinit's namespace-pid directive", flagChar)})
			case 'v', 'V':
				// verbose / version — irrelevant to the converted svc.
			default:
				warns = append(warns, warning{"WARN", fmt.Sprintf("unknown chpst flag -%c", flagChar)})
			}
		}
	}
	// We consumed all args without finding a daemon — chpst-only
	// invocation, unlikely but possible. Emit a NOTE and set no
	// command (emitter will complain).
	warns = append(warns, warning{"NOTE", "chpst ran with no trailing daemon command — resulting slinit file will lack `command =`"})
	return warns
}

func chpstFlagToRlimit(c byte) string {
	switch c {
	case 'p':
		return "nproc"
	case 'f':
		return "fsize"
	case 'r':
		return "rss"
	case 't':
		return "cpu"
	}
	return string(c)
}

// --- emitter ---

func emitSlinitFile(w io.Writer, c *slinitConfig) {
	for _, cm := range c.comments {
		fmt.Fprintf(w, "# %s\n", cm)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "type = %s\n", c.svcType)
	if c.command != "" {
		fmt.Fprintf(w, "command = %s\n", c.command)
	}
	if c.argv0 != "" {
		fmt.Fprintf(w, "command-argv0 = %s\n", lit(c.argv0))
	}
	if c.runAs != "" {
		fmt.Fprintf(w, "run-as = %s\n", c.runAs)
	}
	if len(c.supGroups) > 0 {
		fmt.Fprintf(w, "supplementary-groups = %s\n", strings.Join(c.supGroups, " "))
	}
	if c.envDir != "" {
		fmt.Fprintf(w, "env-dir = %s\n", lit(c.envDir))
	}
	if c.workingDir != "" {
		fmt.Fprintf(w, "working-dir = %s\n", lit(c.workingDir))
	}
	if c.chroot != "" {
		fmt.Fprintf(w, "chroot = %s\n", lit(c.chroot))
	}
	if c.lockFile != "" {
		fmt.Fprintf(w, "lock-file = %s\n", lit(c.lockFile))
	}
	if c.rlimitNofile != "" {
		fmt.Fprintf(w, "rlimit-nofile = %s\n", c.rlimitNofile)
	}
	if c.rlimitCore != "" {
		fmt.Fprintf(w, "rlimit-core = %s\n", c.rlimitCore)
	}
	if c.rlimitData != "" {
		fmt.Fprintf(w, "rlimit-data = %s\n", c.rlimitData)
	}
	// Options bundle newSession + close-fd flags via space-separated
	// tokens per dinit convention.
	var opts []string
	if c.newSession {
		opts = append(opts, "new-session")
	}
	// close-stdin/out/err are their own directives, but slinit also
	// accepts a `close-fds` bundle via options — keeping them separate
	// is more readable.
	sort.Strings(opts)
	if len(opts) > 0 {
		fmt.Fprintf(w, "options = %s\n", strings.Join(opts, " "))
	}
	if c.closeStdin {
		fmt.Fprintln(w, "close-stdin = yes")
	}
	if c.closeStdout {
		fmt.Fprintln(w, "close-stdout = yes")
	}
	if c.closeStderr {
		fmt.Fprintln(w, "close-stderr = yes")
	}
	if c.finishCommand != "" {
		fmt.Fprintf(w, "finish-command = %s\n", c.finishCommand)
	}
	if c.readyCheckCmd != "" {
		fmt.Fprintf(w, "ready-check-command = %s\n", c.readyCheckCmd)
	}
	if c.manual {
		fmt.Fprintln(w, "manual = yes")
	}
	if c.restart != "" {
		fmt.Fprintf(w, "restart = %s\n", c.restart)
	}
	if c.restartDelay != "" {
		fmt.Fprintf(w, "restart-delay = %s\n", c.restartDelay)
	}
	if c.restartLimit != "" {
		fmt.Fprintf(w, "restart-limit-count = %s\n", c.restartLimit)
	}
	if c.hookTimeout != "" {
		fmt.Fprintf(w, "hook-timeout = %s\n", c.hookTimeout)
	}
	for _, k := range c.controls {
		fmt.Fprintf(w, "control-command-%s = %s\n", k.signal, k.command)
	}
	if c.consumerOf != "" {
		fmt.Fprintf(w, "consumer-of = %s\n", c.consumerOf)
	}
	if c.logTypePipe {
		fmt.Fprintln(w, "log-type = pipe")
	}
	for _, d := range c.waitsFor {
		fmt.Fprintf(w, "waits-for: %s\n", d)
	}
}
