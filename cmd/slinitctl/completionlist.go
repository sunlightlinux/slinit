package main

import (
	"embed"
	"sort"
	"strings"
)

// The completion scripts name every command, and every command that
// takes a service name. They were hand-written lists, in the scripts
// built in here and again in completions/, and fell behind: run, edit,
// freeze, reset-failed and others were never completed. The lists are
// now made from the command table (commands, which TestCommandNamesMatchDispatch
// keeps in step with the dispatch) and the descriptions from --help, so
// a new command completes the day it is added.

// The scripts themselves are templates, embedded; completions/ in the
// repository is what they produce (TestShippedCompletionsAreCurrent).
//
//go:embed completion/*.tmpl
var completionTemplates embed.FS

// completionScript is the completion script for shell, with its lists.
func completionScript(shell string) string {
	b, err := completionTemplates.ReadFile("completion/slinitctl." + shell + ".tmpl")
	if err != nil {
		return ""
	}
	return expandCompletion(string(b))
}

// systemctlAliasNames are the systemctl verbs systemctlAlias maps onto
// a command; they are not in the command table. TestAliasNamesComplete
// keeps the list in step with systemctlAlias.
var systemctlAliasNames = []string{"daemon-reload", "list-units", "show-environment", "hibernate", "hybrid-sleep", "force-reload", "kill",
	"check", "condreload", "reload-or-try-restart"}

// completionCommands is every command and alias, sorted.
func completionCommands() []string {
	out := make([]string, 0, len(commands)+len(systemctlAliasNames))
	for c := range commands {
		out = append(out, c)
	}
	for _, a := range systemctlAliasNames {
		if _, dup := commands[a]; !dup {
			out = append(out, a)
		}
	}
	sort.Strings(out)
	return out
}

// serviceArgCommands are those that take a service name to complete:
// the ones whose arity says "Service name required", and a few with a
// usage of their own.
func serviceArgCommands() []string {
	extra := map[string]bool{
		"edit": true, "revert": true, "cat": true, "clean": true, "show": true,
		"status": true, "list-dependencies": true, "set-property": true,
		"mask": true, "unmask": true, "preset": true,
		"attach": true, "catlog": true, "dependents": true,
		"reset-failed": true, "rusage": true,
	}
	// Completed by their own cases: a service is not every argument.
	special := map[string]bool{"setenv": true, "unsetenv": true, "signal": true, "add-dep": true, "rm-dep": true}
	var out []string
	for _, c := range completionCommands() {
		if a, _ := systemctlAlias(c, nil); a != c {
			if c == "force-reload" || c == "kill" {
				out = append(out, c) // a service follows (kill: after -s SIG)
			}
			continue
		}
		if special[c] {
			continue
		}
		if extra[c] || commands[c].usage == "Service name required" {
			out = append(out, c)
		}
	}
	return out
}

// commandDescriptions is each command's description from --help (its
// first line that has one).
func commandDescriptions() map[string]string {
	desc := map[string]string{}
	for c, es := range usageEntries() {
		for _, e := range es {
			if e.desc != "" {
				desc[c] = e.desc
				break
			}
		}
	}
	return desc
}

// zshQuote makes s safe inside a zsh single-quoted 'name:description':
// a further colon is escaped for _describe, a quote cannot appear.
func zshQuote(s string) string {
	return strings.NewReplacer("'", "", ":", `\:`).Replace(s)
}

// optWords are an option's spellings as typed, "--using=" for one that
// takes its value only joined.
func optWords(o cmdOpt) []string {
	var w []string
	for _, n := range o.spellings() {
		if strings.HasPrefix(o.arg, "=") {
			n += "="
		}
		w = append(w, n)
	}
	return w
}

// fishOpt is an option's -s/-l switches for fish's complete.
func fishOpt(o cmdOpt) string {
	var b strings.Builder
	for _, n := range o.spellings() {
		if strings.HasPrefix(n, "--") {
			b.WriteString(" -l " + n[2:])
		} else {
			b.WriteString(" -s " + n[1:])
		}
	}
	switch {
	case o.arg == "PATH" || o.arg == "DIR":
		b.WriteString(" -rF")
	case o.arg == "SERVICE":
		b.WriteString(" -rfa '(__slinitctl_services)'")
	case o.arg != "":
		b.WriteString(" -r")
	}
	return b.String() + " -d '" + strings.ReplaceAll(o.help, "'", "") + "'"
}

// zshGlobalOpt is a global option as an _arguments spec.
func zshGlobalOpt(o cmdOpt) string {
	names := o.spellings()
	help := strings.NewReplacer("'", "", "[", "(", "]", ")").Replace(o.help)
	spec := "'" + names[0] + "[" + help + "]"
	if len(names) > 1 {
		spec = "'(" + strings.Join(names, " ") + ")'{" + strings.Join(names, ",") + "}'[" + help + "]"
	}
	switch o.arg {
	case "":
	case "PATH":
		spec += ":path:_files"
	case "DIR":
		spec += ":dir:_directories"
	case "SERVICE":
		spec += ":service:_slinitctl_services"
	default:
		spec += ":" + strings.ToLower(o.arg) + ": "
	}
	return spec + "'"
}

// expandCompletion fills a completion script's lists.
func expandCompletion(script string) string {
	cmds := completionCommands()
	svc := serviceArgCommands()
	desc := commandDescriptions()
	var zsh, fish strings.Builder
	var globals, globalValue, zshGlobals, fishGlobals []string
	for _, o := range globalOpts {
		globals = append(globals, o.spellings()...)
		if o.arg != "" {
			globalValue = append(globalValue, o.spellings()...)
		}
		zshGlobals = append(zshGlobals, "        "+zshGlobalOpt(o)+"\n")
		fishGlobals = append(fishGlobals, `complete -c slinitctl -n "not __fish_seen_subcommand_from $commands"`+fishOpt(o)+"\n")
	}
	// Each command's own options, completed after it.
	var bashOpts, zshOpts, fishOpts strings.Builder
	for _, c := range cmds {
		opts := commands[c].opts
		if len(opts) == 0 {
			continue
		}
		var words, zd []string
		for _, o := range opts {
			for _, w := range optWords(o) {
				words = append(words, w)
				zd = append(zd, "'"+zshQuote(w)+":"+zshQuote(o.help)+"'")
			}
			fishOpts.WriteString(`complete -c slinitctl -n "__fish_seen_subcommand_from ` + c + `"` + fishOpt(o) + "\n")
		}
		bashOpts.WriteString("        " + c + `) echo "` + strings.Join(words, " ") + `" ;;` + "\n")
		zshOpts.WriteString("                " + c + ") opts=(" + strings.Join(zd, " ") + ") ;;\n")
	}
	for _, c := range cmds {
		d := desc[c]
		if d == "" {
			d = c
		}
		fish.WriteString(`complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a ` + c +
			" -d '" + strings.ReplaceAll(d, "'", "") + "'\n")
		// zsh: 'name:description' in single quotes; a further colon is
		// escaped for _describe, and a quote cannot appear at all.
		d = strings.NewReplacer("'", "", ":", `\:`).Replace(d)
		zsh.WriteString("        '" + c + ":" + d + "'\n")
	}
	return strings.NewReplacer(
		"@@COMMANDS@@", strings.Join(cmds, " "),
		"@@SVCCMDS_BAR@@", strings.Join(svc, "|"),
		"@@SVCCMDS_SP@@", strings.Join(svc, " "),
		"@@ZSH_COMMANDS@@\n", zsh.String(),
		"@@FISH_COMMANDS@@\n", fish.String(),
		"@@GLOBAL_FLAGS@@", strings.Join(globals, " "),
		"@@GLOBAL_VALUE_FLAGS_BAR@@", strings.Join(globalValue, "|"),
		"@@ZSH_GLOBAL_OPTS@@\n", strings.Join(zshGlobals, ""),
		"@@FISH_GLOBAL_OPTS@@\n", strings.Join(fishGlobals, ""),
		"@@BASH_COMMAND_FLAGS@@\n", bashOpts.String(),
		"@@ZSH_COMMAND_FLAGS@@\n", zshOpts.String(),
		"@@FISH_COMMAND_FLAGS@@\n", fishOpts.String(),
	).Replace(script)
}
