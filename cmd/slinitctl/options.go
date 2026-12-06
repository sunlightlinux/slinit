package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"regexp"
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

// checkOptions walks a command's arguments before anything is sent to
// the daemon. An argument that looks like an option and is not one the
// command takes is a usage error naming typed (the verb as typed, so a
// systemctl alias is named as such); --help, and -h, ask for the
// command's help. "--" ends the options: the arguments after it are
// operands even when they start with '-'. It is dropped from what is
// passed on, except for run, which reads it itself; run's options also
// end at its command, whose own options they are.
//
// Service names may start with '-' (config.ValidateServiceName allows
// it, as dinit's does); such a name is reached after "--".
func checkOptions(command, typed string, args []string) (rest []string, help bool, err error) {
	a := commands[command]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if command == "run" {
				return args, false, nil
			}
			return append(args[:i:i], args[i+1:]...), false, nil
		}
		if !isOption(arg) {
			if command == "run" {
				break
			}
			continue
		}
		known, valueNext := false, false
		for _, o := range a.opts {
			if known, valueNext = o.matches(arg); known {
				break
			}
		}
		switch {
		case known && valueNext:
			i++
		case known:
		case arg == "--help" || arg == "-h":
			return nil, true, nil
		default:
			return nil, false, fmt.Errorf("%s: unknown option %s (see slinitctl %s --help)", typed, arg, typed)
		}
	}
	return args, false, nil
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
