// slinit-openrc-convert converts an OpenRC init.d script into a
// slinit service file (dinit-compatible text format). Handles the
// two shapes real openrc scripts take:
//
//  1. Variable-only: `command=…`, `pidfile=…`, `depend() { … }`,
//     no custom start/stop. Extracted directly into slinit
//     directives — no runtime shell hop.
//
//  2. Custom start()/stop() functions (the common case, 58/63
//     scripts in the OpenRC tree). Wrapped so slinit invokes the
//     original script, preserving every ebegin/einfo/start-stop-daemon
//     call the operator wrote. This program runs it (--openrc-run), as
//     slinit's own reader of init.d scripts does: OpenRC's openrc-run
//     refuses to on a system OpenRC did not boot.
//
// Emits WARN/NOTE lines to stderr for anything that can't be mapped
// 1:1 (extra_commands, s6/supervise-daemon selection, keyword
// runlevel gates).
//
// Usage:
//
//	slinit-openrc-convert /etc/init.d/nscd > /etc/slinit.d/nscd
//	slinit-openrc-convert --output-dir=/etc/slinit.d /etc/init.d/*
//	slinit-openrc-convert --dry-run --verbose /etc/init.d/postgresql
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/sunlightlinux/slinit/internal/atomicfile"
	"github.com/sunlightlinux/slinit/internal/openrcrun"
	"github.com/sunlightlinux/slinit/pkg/platform"
)

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-openrc-convert version %s\n", version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--openrc-run" {
		runScript(os.Args[2:])
	}
	var (
		outputDir  string
		dryRun     bool
		verbose    bool
		enableMap  bool
		wrapperCmd string
	)
	flag.StringVar(&outputDir, "output-dir", "", "batch mode: write one slinit file per input into DIR")
	flag.BoolVar(&dryRun, "dry-run", false, "print what would be written without touching the filesystem")
	flag.BoolVar(&verbose, "verbose", false, "also print conversion notes to stderr (warnings are always printed)")
	flag.BoolVar(&enableMap, "enable-map", false, "suggest `slinitctl enable` for scripts symlinked from /etc/runlevels/*")
	flag.StringVar(&wrapperCmd, "wrapper", defaultWrapper(),
		"invocation prefix for the fallback (custom start/stop) path; must run the init.d script when appended with `<script> start`")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, `slinit-openrc-convert — port an OpenRC init.d script to a slinit service file

Usage:
  slinit-openrc-convert [flags] <init.d-script> [init.d-script ...]

Single input (default): output to stdout.
Batch (--output-dir=DIR): one output file per input, named after the input basename.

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
		fmt.Fprintln(os.Stderr, "slinit-openrc-convert: multiple inputs require --output-dir")
		os.Exit(1)
	}
	if outputDir != "" && !dryRun {
		if err := os.MkdirAll(outputDir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-openrc-convert: create output dir: %v\n", err)
			os.Exit(1)
		}
	}

	var enabledHints []string
	var hadErrors bool
	for _, in := range inputs {
		cfg, warns, err := convertScript(in, wrapperCmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit-openrc-convert: %s: %v\n", in, err)
			hadErrors = true
			continue
		}
		name := filepath.Base(in)

		var buf bytes.Buffer
		emitSlinitFile(&buf, cfg)

		if outputDir == "" {
			os.Stdout.Write(buf.Bytes())
		} else {
			outPath := filepath.Join(outputDir, name)
			if dryRun {
				fmt.Fprintf(os.Stderr, "--- would write %s ---\n", outPath)
				os.Stderr.Write(buf.Bytes())
			} else if err := atomicfile.Write(outPath, buf.Bytes(), 0o644, true); err != nil {
				fmt.Fprintf(os.Stderr, "slinit-openrc-convert: write %s: %v\n", outPath, err)
				hadErrors = true
				continue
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
		if enableMap && isOpenrcEnabled(name) {
			enabledHints = append(enabledHints, name)
		}
	}

	if enableMap && len(enabledHints) > 0 {
		fmt.Fprintln(os.Stderr, "\n# OpenRC had these scripts enabled in a runlevel. Suggested slinit enables:")
		for _, n := range enabledHints {
			fmt.Fprintf(os.Stderr, "slinitctl enable %s\n", n)
		}
	}

	if hadErrors {
		os.Exit(1)
	}
}

// defaultWrapper is the command that runs a wrapped script: this program.
func defaultWrapper() string {
	self, err := os.Executable()
	if err != nil {
		self = "/usr/bin/slinit-openrc-convert"
	}
	return self + " --openrc-run"
}

// runScript is --openrc-run SCRIPT ACTION: it runs start, stop or status
// of an init script in place of openrc-run, and does not return.
func runScript(args []string) {
	if len(args) != 2 || !filepath.IsAbs(args[0]) || !slices.Contains(
		[]string{openrcrun.ActionStart, openrcrun.ActionStop, openrcrun.ActionStatus}, args[1]) {
		fmt.Fprintln(os.Stderr, "usage: slinit-openrc-convert --openrc-run /path/to/script start|stop|status")
		os.Exit(1)
	}
	argv := openrcrun.Command("/bin/sh", openrcrun.RCConf, openrcrun.ConfDir, args[0], args[1])
	err := syscall.Exec(argv[0], argv, os.Environ())
	fmt.Fprintf(os.Stderr, "slinit-openrc-convert: %s: %v\n", argv[0], err)
	os.Exit(1)
}

// isOpenrcEnabled reports whether an /etc/runlevels/*/<name> symlink
// exists (OpenRC's "enabled" marker). Silent on missing dirs.
func isOpenrcEnabled(name string) bool {
	matches, _ := filepath.Glob(filepath.Join("/etc/runlevels", "*", name))
	return len(matches) > 0
}

// --- Data structures ---

type warning struct {
	level string // NOTE / WARN
	msg   string
}

type slinitConfig struct {
	svcName            string
	scriptPath         string
	svcType            string
	command            string
	runAs              string
	envFile            string
	workingDir         string
	chroot             string
	pidFile            string
	termSignal         string
	umask              string
	restart            string
	restartDelay       string
	restartLimitCount  string
	restartLimitCounti string // seconds
	noNewPrivs         bool
	preStart           string
	postStart          string
	stopCommand        string

	depends  []string // → depends-on
	waitsFor []string // → waits-for
	comments []string
}

// --- Conversion ---

func convertScript(path, wrapper string) (*slinitConfig, []warning, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil, nil, fmt.Errorf("read: %w", err)
	}
	if !bytes.HasPrefix(data, []byte("#!")) {
		return nil, nil, fmt.Errorf("not a shell script (no shebang)")
	}

	name := filepath.Base(abs)
	cfg := &slinitConfig{
		svcName:    name,
		scriptPath: abs,
		svcType:    "process",
	}

	warns := parseOpenrcScript(cfg, string(data), wrapper)

	// Auto-detect conf.d file (openrc convention: /etc/conf.d/<name>).
	confd := filepath.Join("/etc/conf.d", name)
	if _, err := os.Stat(confd); err == nil {
		if cfg.envFile == "" {
			cfg.envFile = confd
		}
	}

	cfg.comments = append([]string{
		fmt.Sprintf("Converted from OpenRC init.d script: %s", abs),
		"Review the notes above before enabling.",
	}, cfg.comments...)
	return cfg, warns, nil
}

// --- Parser ---

var (
	varAssignRe = regexp.MustCompile(`(?s)^\s*([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)
	funcDefRe   = regexp.MustCompile(`(?s)^\s*([A-Za-z_][A-Za-z0-9_]*)\s*\(\)\s*(\{.*)?$`)

	// logicAssignRe finds an assignment to a variable the converter maps
	// anywhere in a line: after a separator (`[ -n "$x" ] && pidfile=…`,
	// a case arm `*) pidfile=…;;`), behind export/local/readonly, or as a
	// ${var:=default} expansion.
	logicAssignRe = regexp.MustCompile(`(?:^|[\s;&|()!{])(?:(?:export|local|readonly)\s+)?(` +
		mappedVarAlt + `)\+?=|\$\{(` + mappedVarAlt + `):?=`)
)

// withBackgroundArgs appends command_args_background, the arguments
// that make the daemon fork itself: start-stop-daemon passes them after
// command_args when it does not background the daemon
// (sh/start-stop-daemon.sh). A daemon slinit keeps in the foreground
// does not get them.
func withBackgroundArgs(command string, vars map[string]string) string {
	if v := vars["command_args_background"]; v != "" && command != "" {
		return command + " " + v
	}
	return command
}

// mappedVars are the script variables the converter turns into
// directives. Their value has to be a literal known before the script
// runs; anything else is left to openrc-run.
var mappedVars = []string{
	"command", "command_args", "command_args_foreground", "command_args_background", "command_user",
	"command_background", "supervisor", "directory", "chroot", "pidfile",
	"stopsig", "umask", "respawn_delay", "respawn_max", "respawn_period",
	"no_new_privs",
}

var mappedVarAlt = strings.Join(mappedVars, "|")

// lineContinues reports whether a line ends inside a quoted string
// (open) or with an unquoted, unescaped backslash (cont), so the next
// line belongs to it. An unquoted # at the start of a word starts a
// comment, where quotes do not count.
func lineContinues(line string) (open, cont bool) {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\':
			if i == len(line)-1 {
				return quote != 0, quote == 0 || quote == '"'
			}
			i++
		case quote == '"':
			if c == '"' {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return false, false
		}
	}
	return quote != 0, false
}

// heredoc is a here-document a line opens: its body runs from the next
// line up to a line that is exactly word (after leading tabs, with
// <<-).
type heredoc struct {
	word      string
	stripTabs bool
}

// heredocs finds the here-documents a logical line opens, in order:
// <<WORD, <<-WORD, <<'WORD', <<"WORD", <<\WORD, outside quotes and
// comments. <<< (a here-string) opens none, and neither does a shift
// in arithmetic ($((1 << 2))): a word after << that starts with a
// digit, or a << inside (( )), is not taken for a delimiter.
func heredocs(line string) []heredoc {
	var hs []heredoc
	var quote byte
	arith := 0
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
			continue
		case c == '\\':
			i++
			continue
		case quote == '"':
			if c == '"' {
				quote = 0
			}
			continue
		case c == '\'' || c == '"':
			quote = c
			continue
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return hs
		case strings.HasPrefix(line[i:], "(("):
			arith++
			i++
			continue
		case strings.HasPrefix(line[i:], "))") && arith > 0:
			arith--
			i++
			continue
		}
		if !strings.HasPrefix(line[i:], "<<") {
			continue
		}
		if strings.HasPrefix(line[i:], "<<<") {
			i += 2
			continue
		}
		j := i + 2
		h := heredoc{}
		if j < len(line) && line[j] == '-' {
			h.stripTabs = true
			j++
		}
		for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
			j++
		}
		// The delimiter word: quoting any part of it only stops
		// expansion in the body; the quotes are not part of it.
		var w strings.Builder
		quotedWord := false
	word:
		for ; j < len(line); j++ {
			c := line[j]
			switch c {
			case '\'', '"':
				end := strings.IndexByte(line[j+1:], c)
				if end < 0 {
					break word
				}
				w.WriteString(line[j+1 : j+1+end])
				j += end + 1
				quotedWord = true
			case '\\':
				if j+1 < len(line) {
					j++
					w.WriteByte(line[j])
					quotedWord = true
				}
			case ' ', '\t', ';', '&', '|', '<', '>', '(', ')':
				break word
			default:
				w.WriteByte(c)
			}
		}
		i = j - 1
		h.word = w.String()
		if h.word == "" || arith > 0 || (!quotedWord && h.word[0] >= '0' && h.word[0] <= '9') {
			continue
		}
		hs = append(hs, h)
	}
	return hs
}

// shellBlockDelta is how far a top-level line opens (+) or closes (-)
// an if/case/for/while/until block, counted on the line with its
// quoted text removed so a quoted "if" does not count.
func shellBlockDelta(line string) int {
	var b strings.Builder
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' && i+1 < len(line) {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\\':
			i++
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			i = len(line)
		default:
			b.WriteByte(c)
		}
	}
	d := 0
	for _, w := range strings.FieldsFunc(b.String(), func(r rune) bool {
		return r == ' ' || r == '\t' || r == ';' || r == '&' || r == '|' || r == '(' || r == ')'
	}) {
		switch w {
		case "if", "case", "for", "while", "until":
			d++
		case "fi", "esac", "done":
			d--
		}
	}
	return d
}

// parseOpenrcScript is a coarse shell-aware scan. It finds top-level
// variable assignments (before any function opens), notes which
// functions exist, and extracts the body of `depend()` for the
// dependency mapping. Anything more subtle (nested subshells, heredocs
// used as assignments, arrays) drops into the wrap-with-openrc-run
// fallback so no logic is lost.
func parseOpenrcScript(cfg *slinitConfig, script, wrapper string) []warning {
	var warns []warning

	// Collect variables + function names.
	vars := map[string]string{}
	funcs := map[string]bool{}

	// Track the current function we're inside (for depend body).
	inFunc := ""
	braceDepth := 0
	var dependBody []string

	// Mapped variables assigned in shell logic — inside an if/case/loop
	// at top level, behind && or ||, or in a function body — whose value
	// is only known when the script runs. The plain top-level assignment
	// the scan keeps is then not the one OpenRC uses.
	logicSet := map[string]bool{}
	noteLogic := func(line string) {
		for _, m := range logicAssignRe.FindAllStringSubmatch(line, -1) {
			logicSet[m[1]+m[2]] = true
		}
	}
	blockDepth := 0

	// Scan logical lines: a quoted string runs on across newlines, as
	// in command_args="-a<newline>-b", and a trailing backslash joins
	// the next line. Read line by line, the first line of such a value
	// was all the scan saw.
	lines := strings.Split(script, "\n")
	unterminated := false
	unterminatedHeredoc := ""
	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		for {
			open, cont := lineContinues(raw)
			if !open && !cont {
				break
			}
			if i+1 >= len(lines) {
				unterminated = true
				break
			}
			i++
			if cont {
				raw = raw[:len(raw)-1] + lines[i]
			} else {
				raw += "\n" + lines[i]
			}
		}
		// A here-document's body is data, not script: an apostrophe
		// in `Don't forget` opened a quote that ran to the end of the
		// script and swallowed depend() with it. Skip each body up to
		// its terminator line.
		for _, h := range heredocs(raw) {
			closed := false
			for i+1 < len(lines) {
				i++
				body := lines[i]
				if h.stripTabs {
					body = strings.TrimLeft(body, "\t")
				}
				if body == h.word {
					closed = true
					break
				}
			}
			if !closed {
				unterminatedHeredoc = h.word
			}
		}
		line := strings.TrimSpace(raw)

		// Skip comments and blanks.
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Enter/exit function.
		if m := funcDefRe.FindStringSubmatch(line); m != nil {
			inFunc = m[1]
			funcs[inFunc] = true
			braceDepth = 0
			if m[2] == "" {
				continue // the brace opens on a line of its own
			}
			// The brace, and maybe the whole body, is on this line:
			// `depend() { need net; }` was not taken for a function at
			// all, and its dependencies were dropped.
			line = m[2]
		}
		if inFunc != "" {
			if inFunc != "depend" {
				noteLogic(line)
			}
			// Track brace depth cheaply.
			braceDepth += strings.Count(line, "{") - strings.Count(line, "}")
			if inFunc == "depend" {
				dependBody = append(dependBody, line)
			}
			if braceDepth <= 0 {
				inFunc = ""
				braceDepth = 0
			}
			continue
		}

		// Top-level assignment. One inside an if/case/loop is logic.
		if m := varAssignRe.FindStringSubmatch(line); m != nil && blockDepth == 0 {
			// Read as the shell reads it: quotes come off, a backslash
			// in "..." escapes, a trailing comment or a second
			// assignment on the line is not part of the value.
			if kv, rest, persist := readAssignments(line); len(kv) > 0 && persist {
				for _, p := range kv {
					// The shell splits an unquoted expansion on newlines
					// as on spaces; a newline left in would also end a
					// comment line.
					vars[p[0]] = strings.ReplaceAll(p[1], "\n", " ")
				}
				if rest != "" {
					noteLogic(rest)
					blockDepth += shellBlockDelta(rest)
				}
				continue
			}
		}
		// Anything else at top level (`. /etc/rc.conf`, a test, an
		// if/case/loop) is script logic: what it assigns is known only
		// when the script runs.
		noteLogic(line)
		blockDepth += shellBlockDelta(line)
		if blockDepth < 0 {
			blockDepth = 0
		}
	}

	// A mapped value the shell has to compute — $VAR from conf.d or the
	// environment, ${x:-default}, `cmd` or $(cmd) — or one assigned in
	// shell logic cannot be written into the file: slinit expands $VAR
	// in command from its own environment when it loads the service, so
	// command_args="${FOO_OPTS} -f" silently lost FOO_OPTS, and upstream
	// rarpd's if/else turned into a command with neither -f nor -a. Such
	// a script runs through openrc-run, which evaluates it as OpenRC does.
	var dynamic []string
	if unterminated {
		dynamic = append(dynamic, "a quoted string or continued line runs to the end of the script")
	}
	if unterminatedHeredoc != "" {
		dynamic = append(dynamic, fmt.Sprintf("a here-document (<<%s) runs to the end of the script", unterminatedHeredoc))
	}
	for _, k := range mappedVars {
		if logicSet[k] {
			dynamic = append(dynamic, fmt.Sprintf("%s is assigned in shell logic (if/case/loop, && or a function)", k))
		} else if v, ok := vars[k]; ok && strings.ContainsAny(v, "$`") {
			dynamic = append(dynamic, fmt.Sprintf("%s=%q needs the shell to expand it", k, v))
		}
	}

	// The arguments go through eval in start-stop-daemon.sh, which reads
	// the quotes in them. Written back word by word, slinit reads the
	// same words; copied as they stood, \" and a quoted blank came out
	// as other arguments.
	for _, k := range []string{"command_args", "command_args_foreground", "command_args_background"} {
		v, ok := vars[k]
		if !ok || logicSet[k] || strings.ContainsAny(v, "$`") {
			continue
		}
		if words, ok := evalWords(v); ok {
			vars[k] = quoteWords(words)
		} else {
			dynamic = append(dynamic, fmt.Sprintf("%s=%q holds shell syntax the eval in OpenRC acts on", k, v))
		}
	}

	// Apply detected variables.
	if v, ok := vars["command"]; ok {
		cfg.command = v
	}
	if v, ok := vars["command_args"]; ok && cfg.command != "" && v != "" {
		cfg.command += " " + v
	}
	if v, ok := vars["command_args_foreground"]; ok && cfg.command != "" && v != "" {
		cfg.command += " " + v
	}
	if v, ok := vars["command_user"]; ok {
		cfg.runAs = v
	}
	if v, ok := vars["directory"]; ok {
		cfg.workingDir = v
	}
	if v, ok := vars["chroot"]; ok {
		cfg.chroot = v
	}
	if v, ok := vars["pidfile"]; ok {
		cfg.pidFile = v
	}
	if v, ok := vars["stopsig"]; ok {
		cfg.termSignal = v
	}
	if v, ok := vars["umask"]; ok {
		cfg.umask = v
	}
	if v, ok := vars["respawn_delay"]; ok {
		cfg.restartDelay = v
	}
	if v, ok := vars["respawn_max"]; ok {
		cfg.restartLimitCount = v
	}
	if v, ok := vars["respawn_period"]; ok {
		cfg.restartLimitCounti = v
	}
	if v, ok := vars["no_new_privs"]; ok && (v == "yes" || v == "true" || v == "1") {
		cfg.noNewPrivs = true
	}
	if v, ok := vars["description"]; ok {
		cfg.comments = append(cfg.comments, "description: "+v)
	}
	if v, ok := vars["name"]; ok && v != "" {
		cfg.comments = append(cfg.comments, "openrc name: "+v)
	}

	// Warn about openrc-only variables we skip.
	for _, k := range []string{
		"input_file", "output_log", "error_log",
		"output_logger", "error_logger",
		"supervisor", "supervise_daemon_args", "start_stop_daemon_args",
		"capabilities", "secbits",
		"extra_commands", "extra_started_commands", "extra_stopped_commands",
		"required_dirs", "required_files",
	} {
		if v, ok := vars[k]; ok && v != "" {
			warns = append(warns, warning{"WARN", fmt.Sprintf("openrc %s=%q not mapped — review manually", k, v)})
		}
	}

	// Parse depend() body. When the scan ran off the end of the script
	// before reaching depend(), look for it line by line: the script is
	// wrapped, but slinit still orders it only by the dependencies
	// written into the file, and dropping them was silent.
	if (unterminated || unterminatedHeredoc != "") && !funcs["depend"] {
		body, found, closed := rawDependBody(lines)
		switch {
		case found && closed:
			dependBody = body
			warns = append(warns, warning{"WARN",
				"depend() read line by line past text the converter could not parse — check the dependencies against the script"})
		case found:
			warns = append(warns, warning{"WARN",
				"dependencies were not read: depend() follows text the converter could not parse — add them by hand"})
		}
	}
	warns = append(warns, parseDepend(cfg, dependBody)...)

	// Fallback decision: if a custom start()/stop()/start_pre()/etc
	// exists, we cannot safely extract the daemon — the script has
	// its own logic. Wrap via openrc-run so nothing is lost.
	customFuncs := []string{}
	for _, fn := range []string{"start", "stop", "start_pre", "start_post", "stop_pre", "stop_post", "restart", "status", "reload"} {
		if funcs[fn] {
			customFuncs = append(customFuncs, fn)
		}
	}
	if len(customFuncs) > 0 || len(dynamic) > 0 {
		cfg.command = fmt.Sprintf("%s %s start", wrapper, cfg.scriptPath)
		cfg.stopCommand = fmt.Sprintf("%s %s stop", wrapper, cfg.scriptPath)
		// bgprocess makes no sense when we're running openrc-run
		// (which is a scripted lifecycle wrapper).
		cfg.svcType = "scripted"
		// Discard what we grabbed from the script's variables:
		// openrc-run reads them itself when it runs the script, so
		// here they would only duplicate it — restart* would respawn
		// behind its back, run-as would run openrc-run itself as the
		// daemon's user — and they are taken verbatim from shell, so
		// a value like ${respawn_period:-60} or /run/${RC_SVCNAME}.pid
		// made the converted file fail to load.
		var left []string
		for _, f := range []struct {
			name string
			val  *string
		}{
			{"pidfile", &cfg.pidFile},
			{"command_user", &cfg.runAs},
			{"directory", &cfg.workingDir},
			{"stopsig", &cfg.termSignal},
			{"umask", &cfg.umask},
			{"respawn_delay", &cfg.restartDelay},
			{"respawn_max", &cfg.restartLimitCount},
			{"respawn_period", &cfg.restartLimitCounti},
		} {
			if *f.val != "" {
				left = append(left, f.name)
				*f.val = ""
			}
		}
		if cfg.noNewPrivs {
			left = append(left, "no_new_privs")
			cfg.noNewPrivs = false
		}
		cfg.restart = ""
		if len(left) > 0 {
			warns = append(warns, warning{"NOTE", fmt.Sprintf(
				"%s left to %s, which applies them itself", strings.Join(left, ", "), wrapper)})
		}
		if len(customFuncs) > 0 {
			warns = append(warns, warning{"NOTE",
				fmt.Sprintf("custom shell functions %v — wrapped via %s, needed at runtime",
					customFuncs, wrapper)})
		} else {
			warns = append(warns, warning{"WARN", fmt.Sprintf(
				"%s: its value is known only when the script runs, so the script is wrapped via %s, "+
					"needed at runtime — write the values in to run the daemon directly",
				strings.Join(dynamic, "; "), wrapper)})
		}
	} else {
		// command_background=yes is the opposite of a forking daemon: the
		// daemon stays in the foreground and start-stop-daemon backgrounds
		// it and writes the pidfile itself (openrc-run(8)) — a process to
		// slinit, which tracks the PID with no pidfile. So is a daemon kept
		// in the foreground by command_args_foreground or run under
		// supervise-daemon. Otherwise start-stop-daemon expects the daemon
		// to fork itself, which slinit follows through the pidfile.
		// OpenRC respawns a daemon only under supervise-daemon, which
		// is also the only one that reads respawn_*; start-stop-daemon
		// starts it once and leaves it dead when it exits (openrc-run(8),
		// sh/start-stop-daemon.sh). Every converted daemon used to get
		// restart = yes.
		if vars["supervisor"] == "supervise-daemon" {
			cfg.restart = "yes"
			warns = append(warns, superviseRespawn(cfg)...)
		} else {
			cfg.restart = "no"
			var dropped []string
			for _, f := range []struct {
				name string
				val  *string
			}{
				{"respawn_delay", &cfg.restartDelay},
				{"respawn_max", &cfg.restartLimitCount},
				{"respawn_period", &cfg.restartLimitCounti},
			} {
				if *f.val != "" {
					dropped = append(dropped, f.name)
					*f.val = ""
				}
			}
			if len(dropped) > 0 {
				warns = append(warns, warning{"NOTE", fmt.Sprintf(
					"%s left out: OpenRC applies them under supervise-daemon only, and without it does not respawn the daemon (restart = no)",
					strings.Join(dropped, ", "))})
			}
		}
		// Settings OpenRC acts on that have no directive here. A wrapped
		// script keeps them, as openrc-run reads them itself; written
		// out as a plain daemon they are gone.
		for _, k := range []string{
			"notify", "retry", "stopgroup", "procname", "command_progress",
			"start_inactive", "in_background_fake",
			"s6_service_path", "s6_svwait_options_start", "s6_force_kill", "s6_service_timeout_stop",
		} {
			if v, ok := vars[k]; ok && v != "" {
				warns = append(warns, warning{"WARN", fmt.Sprintf("openrc %s=%q not mapped — review manually", k, v)})
			}
		}
		bg := strings.ToLower(vars["command_background"])
		foreground := bg == "yes" || bg == "true" || bg == "1" ||
			vars["command_args_foreground"] != "" || vars["supervisor"] == "supervise-daemon"
		switch {
		case foreground:
			if cfg.pidFile != "" {
				warns = append(warns, warning{"NOTE", fmt.Sprintf(
					"pidfile=%q left out: the daemon runs in the foreground and slinit tracks its PID itself", cfg.pidFile)})
				cfg.pidFile = ""
			}
		case cfg.pidFile != "":
			cfg.svcType = "bgprocess"
			cfg.command = withBackgroundArgs(cfg.command, vars)
		case cfg.command != "":
			cfg.command = withBackgroundArgs(cfg.command, vars)
			warns = append(warns, warning{"WARN", fmt.Sprintf(
				"no command_background and no pidfile: start-stop-daemon expects %s to fork itself, "+
					"which slinit cannot follow without a pid-file — make it run in the foreground, "+
					"or set pid-file and type = bgprocess", cfg.command)})
		}
	}

	// slinit applies chroot to type = process only and refuses to load
	// it on any other type rather than run the service unjailed. Leave
	// it out of the file, where it would stop the service loading, and
	// say so: openrc-run applies it itself for a wrapped script, but a
	// bgprocess daemon will run outside the jail.
	if cfg.chroot != "" && cfg.svcType != "process" {
		if cfg.svcType == "scripted" {
			warns = append(warns, warning{"NOTE", fmt.Sprintf(
				"chroot=%q left to %s (slinit's chroot applies to type = process only)", cfg.chroot, wrapper)})
		} else {
			warns = append(warns, warning{"WARN", fmt.Sprintf(
				"chroot=%q not mapped: slinit's chroot applies to type = process only, "+
					"so this %s service will run OUTSIDE the jail — review manually", cfg.chroot, cfg.svcType)})
		}
		cfg.comments = append(cfg.comments, "openrc chroot: "+cfg.chroot+" (not applied, see the converter's warning)")
		cfg.chroot = ""
	}

	return warns
}

// parseDepend maps openrc dependency verbs onto slinit directives:
//
//	need X     → depends-on: X   (hard dep, must be running)
//	want X     → waits-for: X    (soft; started, but may fail)
//	use X      → waits-for: X    (as on 4.0.2; after:, ordering only, is for 4.1)
//	after X    → waits-for: X    (likewise)
//	before X   → warn, not directly representable in slinit
//	provide X  → warn, no direct equivalent
//	keyword    → warn, runlevel gate
//
// slinit fails the load on any dependency it cannot find, where OpenRC
// skips a use/want/after that is not installed and resolves virtual
// names (net, logger, dns) through other scripts' provide. A soft
// reference is kept only when a script of that name sits beside this
// one, the directory being converted; the rest are left out with a
// note. A need is kept either way, with a warning when it would not
// resolve.
func parseDepend(cfg *slinitConfig, body []string) []warning {
	var warns []warning
	exists := func(n string) bool {
		fi, err := os.Stat(filepath.Join(filepath.Dir(cfg.scriptPath), n))
		return err == nil && fi.Mode().IsRegular()
	}
	soft := func(verb string, names []string, into *[]string) {
		for _, n := range names {
			if exists(n) {
				*into = append(*into, n)
			} else {
				warns = append(warns, warning{"NOTE", fmt.Sprintf(
					"depend `%s %s` left out: no init.d script of that name beside this one (a virtual or uninstalled service)", verb, n)})
			}
		}
	}
	// The body is shell. Each ;-separated command that starts with a
	// dependency verb is mapped; anything else — if/case/loops, local,
	// helper calls — cannot be followed, so a dependency it sets or
	// guards is reported instead of being taken silently.
	depth := 0
	var unparsed []string
	for _, ln := range body {
		for _, cmd := range strings.Split(ln, ";") {
			var fields []string
			for _, f := range strings.Fields(cmd) {
				if f != "{" && f != "}" {
					fields = append(fields, f)
				}
			}
			if len(fields) > 0 && (fields[0] == "then" || fields[0] == "else" || fields[0] == "do") {
				fields = fields[1:]
			}
			if len(fields) == 0 {
				continue
			}
			d := shellBlockDelta(strings.Join(fields, " "))
			verb := fields[0]
			if d != 0 || !dependVerbs[verb] {
				unparsed = append(unparsed, strings.Join(fields, " "))
				if depth += d; depth < 0 {
					depth = 0
				}
				continue
			}
			var rest []string
			for _, n := range fields[1:] {
				if strings.ContainsAny(n, "$`") {
					warns = append(warns, warning{"WARN", fmt.Sprintf(
						"depend `%s %s` left out: the name is known only when the script runs — review manually", verb, n)})
					continue
				}
				rest = append(rest, n)
			}
			if len(rest) == 0 {
				continue
			}
			if depth > 0 && verb != "config" {
				warns = append(warns, warning{"WARN", fmt.Sprintf(
					"depend `%s %s` sits inside shell logic in depend(); mapped as if unconditional — review manually",
					verb, strings.Join(rest, " "))})
			}
			switch verb {
			case "need":
				cfg.depends = append(cfg.depends, rest...)
				for _, n := range rest {
					if !exists(n) {
						warns = append(warns, warning{"WARN", fmt.Sprintf(
							"depend `need %s`: no init.d script of that name beside this one — the service will not load until a slinit service %q exists", n, n)})
					}
				}
			case "want":
				soft(verb, rest, &cfg.waitsFor)
			case "use", "after":
				soft(verb, rest, &cfg.waitsFor)
			case "before":
				warns = append(warns, warning{"WARN", fmt.Sprintf("depend `before %v` not mappable — invert on the target side", rest)})
			case "provide":
				warns = append(warns, warning{"NOTE", fmt.Sprintf("depend `provide %v` — no direct slinit alias; consumers must depend on this svc's actual name", rest)})
			case "keyword":
				warns = append(warns, keywordWarning(rest))
			case "config":
				warns = append(warns, warning{"NOTE", fmt.Sprintf("depend `config %v` — openrc dependency-cache input, nothing to map", rest)})
			}
		}
	}
	if len(unparsed) > 0 {
		warns = append(warns, warning{"WARN", fmt.Sprintf(
			"depend() has shell the converter cannot follow (%q); a dependency it sets or guards is "+
				"mapped as if unconditional, or not at all — review manually", unparsed)})
	}
	return warns
}

// keywordWarning reports a `keyword` line. One that keeps the service off
// a platform slinit detects has to be seen: the converted service starts
// there all the same. It is not written out, as slinit fails a depends-on
// on a service it skips, where OpenRC goes on without it.
func keywordWarning(words []string) warning {
	var skip []string
	for _, w := range words {
		for _, t := range platform.AllTypes() {
			if strings.HasPrefix(w, "-") && platform.MatchesKeyword(w, t) {
				skip = append(skip, w)
			}
		}
	}
	if len(skip) == 0 {
		return warning{"NOTE", fmt.Sprintf("depend `keyword %v` — openrc runlevel gate; slinit uses condition-* predicates instead", words)}
	}
	list := strings.Join(skip, " ")
	return warning{"WARN", fmt.Sprintf("depend `keyword %s` not converted, so the service starts on these platforms too — "+
		"add `keyword = %s` if nothing that needs it runs there", list, list)}
}

// rawDependBody finds depend() in the script's physical lines, without
// joining quoted or continued lines, for a script whose logical-line
// scan never got there. closed is false when no line ends its braces.
func rawDependBody(lines []string) (body []string, found, closed bool) {
	depth := 0
	for _, ln := range lines {
		line := strings.TrimSpace(ln)
		if !found {
			m := funcDefRe.FindStringSubmatch(line)
			if m == nil || m[1] != "depend" {
				continue
			}
			found = true
			if m[2] == "" {
				continue
			}
			line = m[2]
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		body = append(body, line)
		depth += strings.Count(line, "{") - strings.Count(line, "}")
		if depth <= 0 {
			return body, true, true
		}
	}
	return body, found, false
}

// dependVerbs are the depend() commands parseDepend maps or reports.
var dependVerbs = map[string]bool{
	"need": true, "want": true, "use": true, "after": true,
	"before": true, "provide": true, "keyword": true, "config": true,
}

// stripQuotes removes surrounding "..." or '...' from a value (single
// pair only, not shell-quote-aware — the runit converter's shellFields
// gets a workout but openrc assignments are simpler in practice).
func stripQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// --- Emitter ---

func emitSlinitFile(w io.Writer, c *slinitConfig) {
	for _, cm := range c.comments {
		fmt.Fprintf(w, "# %s\n", cm)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "type = %s\n", c.svcType)
	if c.command != "" {
		fmt.Fprintf(w, "command = %s\n", c.command)
	}
	if c.stopCommand != "" {
		fmt.Fprintf(w, "stop-command = %s\n", c.stopCommand)
	}
	if c.runAs != "" {
		fmt.Fprintf(w, "run-as = %s\n", c.runAs)
	}
	if c.envFile != "" {
		fmt.Fprintf(w, "env-file = %s\n", c.envFile)
		// The script sources it: quotes are not part of a value.
		fmt.Fprintln(w, "env-file-format = systemd")
	}
	if c.workingDir != "" {
		fmt.Fprintf(w, "working-dir = %s\n", c.workingDir)
	}
	if c.chroot != "" {
		fmt.Fprintf(w, "chroot = %s\n", c.chroot)
	}
	if c.pidFile != "" {
		fmt.Fprintf(w, "pid-file = %s\n", c.pidFile)
	}
	if c.termSignal != "" {
		fmt.Fprintf(w, "term-signal = %s\n", c.termSignal)
	}
	if c.umask != "" {
		fmt.Fprintf(w, "umask = %s\n", c.umask)
	}
	if c.noNewPrivs {
		// An options member; `no-new-privs = yes` is an unknown setting.
		fmt.Fprintln(w, "options = no-new-privs")
	}
	if c.restart != "" && c.svcType == "process" {
		fmt.Fprintf(w, "restart = %s\n", c.restart)
	}
	if c.restartDelay != "" {
		fmt.Fprintf(w, "restart-delay = %s\n", c.restartDelay)
	}
	if c.restartLimitCount != "" {
		fmt.Fprintf(w, "restart-limit-count = %s\n", c.restartLimitCount)
	}
	if c.restartLimitCounti != "" {
		fmt.Fprintf(w, "restart-limit-interval = %s\n", c.restartLimitCounti)
	}
	for _, d := range c.depends {
		fmt.Fprintf(w, "depends-on: %s\n", d)
	}
	for _, d := range c.waitsFor {
		fmt.Fprintf(w, "waits-for: %s\n", d)
	}
}

// superviseRespawn writes the respawn limit supervise-daemon runs a
// daemon under. slinit's own default is 3 restarts in 10 seconds,
// supervise-daemon's is 10 in 120, so a value the script leaves unset
// has to be written out; and supervise-daemon's durations take a unit
// and mean "for the life of the supervisor" when the period is 0, neither
// of which slinit reads the same way.
func superviseRespawn(cfg *slinitConfig) []warning {
	var warns []warning
	var defaulted []string
	bad := func(name, v, used string) {
		warns = append(warns, warning{"WARN", fmt.Sprintf(
			"%s=%q is not a value supervise-daemon accepts — %s used", name, v, used)})
	}
	if v := cfg.restartDelay; v != "" {
		if secs, ok := openrcSeconds(v); ok {
			cfg.restartDelay = secs
		} else {
			bad("respawn_delay", v, "slinit's default delay")
			cfg.restartDelay = ""
		}
	}
	if v := cfg.restartLimitCount; v != "" {
		if n, err := strconv.Atoi(v); err != nil || n < 0 {
			bad("respawn_max", v, superviseRespawnMax)
			cfg.restartLimitCount = superviseRespawnMax
		}
	} else {
		cfg.restartLimitCount = superviseRespawnMax
		defaulted = append(defaulted, "respawn_max = "+superviseRespawnMax)
	}
	if v := cfg.restartLimitCounti; v != "" {
		secs, ok := openrcSeconds(v)
		switch {
		case !ok:
			bad("respawn_period", v, superviseRespawnPeriod+" seconds")
			secs = superviseRespawnPeriod
		case secs == "0":
			secs = "infinity"
		}
		cfg.restartLimitCounti = secs
	} else {
		cfg.restartLimitCounti = superviseRespawnPeriod
		defaulted = append(defaulted, "respawn_period = "+superviseRespawnPeriod)
	}
	if len(defaulted) > 0 {
		warns = append(warns, warning{"NOTE", fmt.Sprintf(
			"%s not set: supervise-daemon's default written out, slinit's own differs",
			strings.Join(defaulted, ", "))})
	}
	return warns
}

// supervise-daemon's defaults (supervise-daemon.c). The period is that
// of OpenRC master since ae3f7ad7a8, as in slinit-supervise-daemon; the
// releases up to 0.64.4 have 12.
const (
	superviseRespawnMax    = "10"
	superviseRespawnPeriod = "120"
)

// openrcSeconds reads a duration as OpenRC's parse_duration does — a
// whole number with an optional unit, seconds without one — and returns
// it in seconds, the only form slinit takes.
func openrcSeconds(v string) (string, bool) {
	end := strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(v)
	}
	n, err := strconv.ParseInt(v[:end], 10, 64)
	if err != nil {
		return "", false
	}
	var unit float64
	switch v[end:] {
	case "ms", "miliseconds":
		unit = 0.001
	case "", "s", "sec", "seconds":
		unit = 1
	case "m", "min", "minutes":
		unit = 60
	case "h", "hour":
		unit = 3600
	default:
		return "", false
	}
	return strconv.FormatFloat(float64(n)*unit, 'f', -1, 64), true
}

// assignNameRe matches the NAME= that starts an assignment word.
var assignNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// readAssignments reads the assignment words that open a line, as the
// shell does: 'literal', "with \" \\ \$ \` escapes", and \x outside
// quotes. The value ends at an unquoted blank, `;` or newline, so a
// trailing `# comment` is not part of it, and `a=1 b=2` is two
// assignments. A `$…`, `${…}`, `$(…)` or backtick expansion is kept as
// written for the caller to see. rest is what follows the assignments
// (other than a comment); persist is false when a command word follows
// without a `;`, as in `VAR=x cmd`, where the shell sets VAR for that
// command only.
func readAssignments(line string) (kv [][2]string, rest string, persist bool) {
	i := 0
	for {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if !assignNameRe.MatchString(line[i:]) {
			break
		}
		eq := strings.IndexByte(line[i:], '=')
		name := line[i : i+eq]
		i += eq + 1
		var val strings.Builder
	value:
		for i < len(line) {
			c := line[i]
			switch c {
			case ' ', '\t', ';', '\n', '&', '|', ')', '<', '>':
				break value
			case '\\':
				if i+1 < len(line) {
					i++
					val.WriteByte(line[i])
				}
				i++
			case '\'':
				end := strings.IndexByte(line[i+1:], '\'')
				if end < 0 {
					val.WriteString(line[i+1:])
					i = len(line)
					break value
				}
				val.WriteString(line[i+1 : i+1+end])
				i += end + 2
			case '"':
				i++
				for i < len(line) && line[i] != '"' {
					if line[i] == '\\' && i+1 < len(line) && strings.IndexByte("\"\\$`\n", line[i+1]) >= 0 {
						i++
					}
					val.WriteByte(line[i])
					i++
				}
				if i < len(line) {
					i++
				}
			case '$', '`':
				// An expansion runs to its closing bracket, blanks and
				// all; it is kept whole, and the caller sends the script
				// through the shell for it.
				j := expansionEnd(line, i)
				val.WriteString(line[i:j])
				i = j
			default:
				val.WriteByte(c)
				i++
			}
		}
		kv = append(kv, [2]string{name, val.String()})
	}
	if len(kv) == 0 {
		return nil, "", false
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	switch {
	case i >= len(line), line[i] == '#':
		return kv, "", true
	case line[i] == ';' || line[i] == '\n':
		return kv, strings.TrimSpace(strings.TrimLeft(line[i:], ";\n")), true
	}
	return kv, strings.TrimSpace(line[i:]), false
}

// expansionEnd is the index just past the shell expansion that starts
// at line[i] ($NAME, ${…}, $(…), $((…)) or `…`).
func expansionEnd(line string, i int) int {
	if line[i] == '`' {
		if j := strings.IndexByte(line[i+1:], '`'); j >= 0 {
			return i + j + 2
		}
		return len(line)
	}
	i++
	if i >= len(line) {
		return i
	}
	open, close := byte(0), byte(0)
	switch line[i] {
	case '{':
		open, close = '{', '}'
	case '(':
		open, close = '(', ')'
	}
	if open == 0 {
		for i < len(line) && (line[i] == '_' || line[i] >= '0' && line[i] <= '9' ||
			line[i] >= 'a' && line[i] <= 'z' || line[i] >= 'A' && line[i] <= 'Z') {
			i++
		}
		return i
	}
	depth := 0
	for ; i < len(line); i++ {
		switch line[i] {
		case open:
			depth++
		case close:
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return len(line)
}

// evalWords reads s as the words OpenRC's start-stop-daemon.sh hands
// to `eval` (command_args, command_args_foreground and _background are
// expanded unquoted into an eval, so quotes in them group words). ok is
// false when s holds anything the shell would act on, not pass on: an
// expansion, or an unquoted ; & | < > ( ) * ? [ ~ # .
func evalWords(s string) (words []string, ok bool) {
	var cur strings.Builder
	inWord := false
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case ' ', '\t', '\n':
			flush()
		case '\\':
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
			inWord = true
		case '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, false
			}
			cur.WriteString(s[i+1 : i+1+end])
			i += end + 1
			inWord = true
		case '"':
			i++
			closed := false
			for ; i < len(s); i++ {
				if s[i] == '"' {
					closed = true
					break
				}
				if s[i] == '$' || s[i] == '`' {
					return nil, false
				}
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0 {
					i++
				}
				cur.WriteByte(s[i])
			}
			if !closed {
				return nil, false
			}
			inWord = true
		case '$', '`', ';', '&', '|', '<', '>', '(', ')', '*', '?', '[', '~', '#':
			return nil, false
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	flush()
	return words, true
}

// quoteWords writes words back as a slinit command line: a word with a
// blank (any of Unicode), a quote or a backslash in it is double-quoted,
// with " and \ escaped, and an empty one is "".
func quoteWords(words []string) string {
	out := make([]string, len(words))
	for i, w := range words {
		if w == "" || strings.ContainsAny(w, "\"'\\") || strings.ContainsFunc(w, unicode.IsSpace) {
			w = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(w) + `"`
		}
		out[i] = w
	}
	return strings.Join(out, " ")
}
