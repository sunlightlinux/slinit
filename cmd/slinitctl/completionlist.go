package main

import (
	"bufio"
	"bytes"
	"embed"
	"regexp"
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
var systemctlAliasNames = []string{"daemon-reload", "list-units", "show-environment", "hibernate", "hybrid-sleep", "force-reload", "kill"}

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
		"mask": true, "unmask": true,
		"attach": true, "catlog": true, "dependents": true,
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

var usageCommandLine = regexp.MustCompile(`^  ([a-z][a-z0-9-]*)\b(.*)$`)

// commandDescriptions reads each command's description from --help: the
// text after its usage on the line, with its continuation lines.
func commandDescriptions() map[string]string {
	var buf bytes.Buffer
	printUsage(&buf)
	desc := map[string]string{}
	inCommands := false
	cur := "" // the command whose description continuation lines extend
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
			cur = ""
			if _, seen := desc[m[1]]; seen {
				continue // a second usage line of the same command
			}
			cur = m[1]
			// The description follows the usage after a run of spaces.
			if i := strings.Index(m[2], "  "); i >= 0 {
				desc[cur] = strings.TrimSpace(m[2][i:])
			} else {
				desc[cur] = ""
			}
			continue
		}
		// A deeper-indented line continues the description.
		if cur != "" && strings.HasPrefix(line, "    ") {
			desc[cur] = strings.TrimSpace(desc[cur] + " " + strings.TrimSpace(line))
			continue
		}
		cur = ""
	}
	return desc
}

// expandCompletion fills a completion script's lists.
func expandCompletion(script string) string {
	cmds := completionCommands()
	svc := serviceArgCommands()
	desc := commandDescriptions()
	var zsh, fish strings.Builder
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
	).Replace(script)
}
