package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// cmdOpt is one option of a command, or one global option. The command
// table (commands) lists each command's own: they are what is accepted
// after the verb, what VERB --help prints, and what the completion
// scripts offer.
type cmdOpt struct {
	names string // every spelling, ", "-separated: "-r, --reverse"
	// arg names the value the option takes, "" for none. The value may
	// follow as the next argument, or be joined: --name=VALUE, -pVALUE.
	// "=VALUE" means only the joined --name=VALUE form.
	arg  string
	help string
}

func (o cmdOpt) spellings() []string { return strings.Split(o.names, ", ") }

// matches says whether a is this option, and whether the option's value
// is the next argument.
func (o cmdOpt) matches(a string) (ok, valueNext bool) {
	for _, n := range o.spellings() {
		switch {
		case a == n:
			return true, o.arg != "" && !strings.HasPrefix(o.arg, "=")
		case o.arg != "" && strings.HasPrefix(n, "--") && strings.HasPrefix(a, n+"="):
			return true, false
		case o.arg != "" && len(n) == 2 && strings.HasPrefix(a, n):
			return true, false // -pVALUE
		}
	}
	return false, false
}

// synopsis is the option as --help shows it: "-d, --depth N".
func (o cmdOpt) synopsis() string {
	switch {
	case o.arg == "":
		return o.names
	case strings.HasPrefix(o.arg, "="):
		return o.names + o.arg
	}
	return o.names + " " + o.arg
}

// isOption says whether a looks like an option: "-" alone is an operand
// (activate-profile - clears the profile).
func isOption(a string) bool { return len(a) > 1 && a[0] == '-' }

// verbArgs is a command's arguments once checkOptions has read them.
type verbArgs struct {
	// args are the arguments before "--", the systemctl no-ops taken
	// out. For run, which reads "--" itself, all of them, "--" kept.
	args []string
	// tail are the arguments after "--": operands, whatever they look
	// like, which no flag stripping may see.
	tail []string
	help bool // --help or -h: print the command's help
	// system: --system was given after the command, accepted when the
	// instance spoken to is the system one (main decides).
	system bool
	// quiet: -q or --quiet was given after a command that does not list
	// it; systemctl takes it after any.
	quiet bool
}

// systemctlNoOps are systemctl options that only shape its output, or
// ask for what slinit does anyway. Typed by habit after any command,
// they are accepted and do nothing, unless the command has an option of
// the same spelling, which wins. They are listed in VERB --help on one
// line and not offered by the completions.
var systemctlNoOps = []cmdOpt{
	{names: "--no-pager", help: "slinitctl never pages"},
	{names: "--no-legend", help: "accepted"},
	{names: "--plain", help: "accepted"},
	{names: "--no-ask-password", help: "slinitctl never asks for one"},
	// What systemd's package macros and helpers pass along with enable,
	// disable, preset and shutdown.
	{names: "--no-reload", help: "enable and disable reload nothing anyway"},
	{names: "--no-warn", help: "accepted"},
	{names: "--no-wall", help: "accepted; the wall is PID 1's own (slinit --no-wall)"},
	{names: "-l, --full", help: "slinitctl does not shorten lines"},
	{names: "-a, --all", help: "the list shows every loaded service already"},
	{names: "--system", help: "when the instance spoken to is the system one"},
}

// isGlobalNoOp reports whether a is one of systemctlNoOps that means
// nothing before the command either, where systemctl takes it as well
// (`systemctl --no-pager status x`). --all does: it is about what is
// listed.
func isGlobalNoOp(a string) bool {
	return slices.ContainsFunc(systemctlNoOps, func(o cmdOpt) bool {
		return o.names != "-a, --all" && slices.Contains(o.spellings(), a)
	})
}

// leadingVerbOption says how many of args, the first of them an option
// found before the command, belong to the command: systemctl takes a
// verb's options there too (`systemctl --now disable x`, `systemctl
// --failed`). They are handed to the command, which refuses one it has
// not got. -p is not among them: here it names the socket.
func leadingVerbOption(args []string) int {
	switch a := args[0]; {
	case a == "--now", a == "--failed", a == "--value",
		strings.HasPrefix(a, "--state="), strings.HasPrefix(a, "--type="),
		strings.HasPrefix(a, "--property="):
		return 1
	case a == "--state", a == "--type", a == "-t", a == "--property":
		return min(2, len(args))
	}
	return 0
}

// asksForList reports an option that, with no command, means the list.
func asksForList(a string) bool {
	name, _, _ := strings.Cut(a, "=")
	return name == "--failed" || name == "--state" || name == "--type" || name == "-t"
}

// allListVerbs are the commands whose listing already shows what
// systemctl's -a/--all adds (inactive units): every one loaded, or
// every file. Elsewhere --all means something else, or nothing.
var allListVerbs = map[string]bool{
	"list": true, "ls": true, "list5": true, "list-timers": true,
	"list-sockets": true, "list-paths": true, "list-unit-files": true,
}

// noOpsFor are the systemctl no-ops command accepts: none for run,
// whose options are systemd-run's, and none that the command has as an
// option of its own (status -l, signal -l, edit --full, reset-failed
// --all).
func noOpsFor(command string) []cmdOpt {
	if command == "run" {
		return nil
	}
	var out []cmdOpt
	for _, o := range systemctlNoOps {
		if o.names == "-a, --all" && !allListVerbs[command] {
			continue
		}
		var names []string
		for _, n := range o.spellings() {
			if !slices.ContainsFunc(commands[command].opts, func(c cmdOpt) bool { return slices.Contains(c.spellings(), n) }) {
				names = append(names, n)
			}
		}
		if len(names) > 0 {
			o.names = strings.Join(names, ", ")
			out = append(out, o)
		}
	}
	return out
}

// optionHint is said after an option slinitctl refuses where a script
// written for systemctl meets it: what to type instead.
func optionHint(command, opt string) string {
	name, _, _ := strings.Cut(opt, "=")
	switch {
	case name == "--type" || name == "-t":
		return "; every slinit unit is a service: leave it out"
	case name == "--no-block":
		return "; put it before the command (or --no-wait, the same)"
	case name == "--user":
		return "; it chooses the instance: put it before the command"
	}
	return ""
}

// checkOptions walks a command's arguments before anything is sent to
// the daemon. An argument that looks like an option and is not one the
// command takes is a usage error naming typed (the verb as typed, so a
// systemctl alias is named as such); --help, and -h, ask for the
// command's help. "--" ends the options: what follows is operands even
// when they start with '-'. run reads "--" itself, and its options also
// end at its command, whose own options they are.
//
// Service names may start with '-' (config.ValidateServiceName allows
// it, as dinit's does); such a name is reached after "--".
func checkOptions(command, typed string, args []string) (verbArgs, error) {
	a := commands[command]
	noOps := noOpsFor(command)
	var v verbArgs
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if command == "run" {
				v.args = append(v.args, args[i:]...)
				return v, nil
			}
			v.tail = append([]string{}, args[i+1:]...)
			return v, nil
		}
		if !isOption(arg) {
			v.args = append(v.args, arg)
			if command == "run" {
				v.args = append(v.args, args[i+1:]...)
				return v, nil
			}
			continue
		}
		known, valueNext := false, false
		for _, o := range a.opts {
			if known, valueNext = o.matches(arg); known {
				break
			}
		}
		noOp := false
		for _, o := range noOps {
			if ok, _ := o.matches(arg); ok {
				noOp = true
			}
		}
		switch {
		case known && valueNext:
			v.args = append(v.args, arg)
			if i+1 < len(args) {
				i++
				v.args = append(v.args, args[i])
			}
		case known:
			v.args = append(v.args, arg)
		case noOp:
			v.system = v.system || arg == "--system"
		case (arg == "-q" || arg == "--quiet") && command != "run":
			v.quiet = true
		case arg == "--help" || arg == "-h":
			return verbArgs{help: true}, nil
		default:
			return verbArgs{}, fmt.Errorf("%s: unknown option %s%s (see slinitctl %s --help)",
				typed, arg, optionHint(command, arg), typed)
		}
	}
	return v, nil
}

// tailConflict is an operand after "--" that command's own parser,
// which reads all its arguments, would still take for its option: ""
// when there is none. The lifecycle and systemctl verbs' flags are set
// aside before "--" only, so they have none.
func tailConflict(command string, tail []string) string {
	if lifecycleVerbs[command] || scriptVerbs[command] {
		return ""
	}
	for _, t := range tail {
		for _, o := range commands[command].opts {
			if ok, _ := o.matches(t); ok {
				return t
			}
		}
	}
	return ""
}

// usageEntry is one line of --help's command list: a synopsis and what
// it does.
type usageEntry struct{ synopsis, desc string }

var (
	usageCommandLine = regexp.MustCompile(`^  ([a-z][a-z0-9-]*)\b(.*)$`)
	usageNameList    = regexp.MustCompile(`^[a-z][a-z0-9-]*( \| [a-z][a-z0-9-]*)+$`)
)

// descColumn is where --help's descriptions start; a line indented to it
// continues the description, one indented less continues the synopsis.
const descColumn = 27

// usageEntries reads --help's command list: for each command, its lines
// in order. "halt | poweroff | reboot" is a line for each of them.
func usageEntries() map[string][]usageEntry {
	var buf bytes.Buffer
	printUsage(&buf)
	out := map[string][]usageEntry{}
	var cur []*usageEntry // the entries the next continuation line extends
	inCommands := false
	sc := bufio.NewScanner(&buf)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "Commands:") {
			inCommands = true
			continue
		}
		if !inCommands {
			continue
		}
		if m := usageCommandLine.FindStringSubmatch(line); m != nil {
			text := strings.TrimSpace(m[1] + m[2])
			e := usageEntry{synopsis: text}
			// The description follows the synopsis after a run of spaces.
			if i := strings.Index(text, "  "); i >= 0 {
				e.synopsis, e.desc = text[:i], strings.TrimSpace(text[i:])
			}
			names := []string{m[1]}
			if usageNameList.MatchString(e.synopsis) {
				names = strings.Split(e.synopsis, " | ")
			}
			cur = cur[:0]
			for _, n := range names {
				out[n] = append(out[n], e)
				cur = append(cur, &out[n][len(out[n])-1])
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case len(cur) > 0 && strings.HasPrefix(line, strings.Repeat(" ", descColumn)):
			for _, e := range cur {
				e.desc = strings.TrimSpace(e.desc + " " + trimmed)
			}
		case len(cur) > 0 && strings.HasPrefix(line, "    "):
			for _, e := range cur {
				e.synopsis += " " + trimmed
			}
		default:
			cur = cur[:0]
		}
	}
	return out
}

// helpSameAs are the commands --help lists under another name.
var helpSameAs = map[string]string{
	"ls": "list", "cont": "continue", "condrestart": "try-restart",
	"is-older-than": "is-newer-than", "query-load-mech": "load-mech",
	"switch_root": "switch-root", "soft-reboot": "softreboot",
	"unset-environment": "set-environment",
}

// printCommandHelp prints VERB --help: the command's synopsis, what it
// does, and its own options.
func printCommandHelp(w io.Writer, verb string) {
	entries := usageEntries()
	name := verb
	if _, ok := entries[name]; !ok {
		name = helpSameAs[verb]
	}
	es := entries[name]
	for i, e := range es {
		lead := "Usage:"
		if i > 0 {
			lead = "      "
		}
		syn := e.synopsis
		if name != verb && strings.HasPrefix(syn, name) {
			syn = verb + strings.TrimPrefix(syn, name)
		}
		if usageNameList.MatchString(syn) {
			syn = verb // halt | poweroff | ...: this one
		}
		fmt.Fprintf(w, "%s slinitctl %s\n", lead, syn)
	}
	if len(es) == 0 {
		fmt.Fprintf(w, "Usage: slinitctl %s\n", verb)
	}
	desc := ""
	for _, e := range es {
		if e.desc != "" {
			desc = e.desc
			break
		}
	}
	if desc == "" {
		desc = "(no description)"
	}
	fmt.Fprintln(w, desc)
	if opts := commands[verb].opts; len(opts) > 0 {
		fmt.Fprintln(w, "\nOptions:")
		printOpts(w, opts)
	}
	if noOps := noOpsFor(verb); len(noOps) > 0 {
		var names []string
		for _, o := range noOps {
			names = append(names, o.spellings()...)
		}
		fmt.Fprintf(w, "\nAccepted for systemctl compatibility, no effect: %s\n", strings.Join(names, ", "))
	}
	fmt.Fprintln(w, "\nThe global options are listed by slinitctl --help.")
}

// printOpts prints options as --help lists them.
func printOpts(w io.Writer, opts []cmdOpt) {
	for _, o := range opts {
		s := o.synopsis()
		if len(s) > descColumn-4 {
			fmt.Fprintf(w, "  %s\n%s%s\n", s, strings.Repeat(" ", descColumn), o.help)
			continue
		}
		fmt.Fprintf(w, "  %-*s%s\n", descColumn-2, s, o.help)
	}
}
