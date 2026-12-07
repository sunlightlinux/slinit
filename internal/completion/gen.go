package completion

import (
	"fmt"
	"sort"
	"strings"
)

// Spec is what one tool's completions are made from.
type Spec struct {
	Name    string   // the installed name, and the file name under completions/
	Aliases []string // other names the tool is installed under
	Help    string   // the tool's --help text; see ParseHelp
	Source  string   // optional: a directory of Go files whose flag registrations add options
	// VerbArgs says what the words after a verb are, where a read-only
	// source for them exists: "service", "session", "user" or "seat".
	VerbArgs map[string]string
	// OptArgs says what an option's value is: those, or "file". The key
	// is either spelling of the option.
	OptArgs map[string]string
	// Operand is what a word that is not an option nor a verb is; for a
	// tool with verbs it is the word before the verb (rc-service
	// SERVICE ACTION).
	Operand string
}

// Shells are the scripts made, and the extension of each.
var Shells = []string{"bash", "zsh", "fish"}

// resolved is a Spec after its help and source are read.
type resolved struct {
	Spec
	opts  []Opt
	verbs []Verb
}

func resolve(s Spec) (*resolved, error) {
	opts, verbs := ParseHelp(s.Name, s.Help)
	if s.Source != "" {
		more, err := FlagsFromSource(s.Source)
		if err != nil {
			return nil, err
		}
		opts = append(opts, more...)
	}
	// The same option may be listed twice (a help that gives -U twice,
	// a flag that the help repeats): the first wins.
	seen := map[string]bool{}
	var uniq []Opt
	for _, o := range opts {
		if seen[o.Short] && o.Short != "" || seen[o.Long] && o.Long != "" {
			continue
		}
		seen[o.Short], seen[o.Long] = true, true
		uniq = append(uniq, o)
	}
	sort.SliceStable(uniq, func(i, j int) bool { return uniq[i].sortKey() < uniq[j].sortKey() })
	vseen := map[string]bool{}
	var uv []Verb
	for _, v := range verbs {
		if !vseen[v.Name] {
			vseen[v.Name] = true
			uv = append(uv, v)
		}
	}
	sort.Slice(uv, func(i, j int) bool { return uv[i].Name < uv[j].Name })
	r := &resolved{Spec: s, opts: uniq, verbs: uv}
	if len(uniq) == 0 && len(uv) == 0 {
		return nil, fmt.Errorf("%s: no options or verbs found in the help", s.Name)
	}
	for k := range s.OptArgs {
		if !r.hasOpt(k) {
			return nil, fmt.Errorf("%s: OptArgs names %s, which the tool does not have", s.Name, k)
		}
	}
	for k := range s.VerbArgs {
		if !vseen[k] {
			return nil, fmt.Errorf("%s: VerbArgs names %s, which the tool does not have", s.Name, k)
		}
	}
	return r, nil
}

func (o Opt) sortKey() string { return strings.TrimLeft(o.Long+o.Short, "-") }

func (o Opt) spellings() []string {
	var w []string
	if o.Short != "" {
		w = append(w, o.Short)
	}
	if o.Long != "" {
		w = append(w, o.Long)
	}
	return w
}

// words are the option as typed; a long one written with =VALUE ends in "=".
func (o Opt) words() []string {
	w := o.spellings()
	if o.Eq && o.Long != "" {
		w[len(w)-1] += "="
	}
	return w
}

// hasOpt is whether the tool has an option spelled so.
func (r *resolved) hasOpt(spelling string) bool {
	for _, o := range r.opts {
		for _, s := range o.spellings() {
			if s == spelling {
				return true
			}
		}
	}
	return false
}

func (r *resolved) kindOf(o Opt) string {
	for _, s := range o.spellings() {
		if k := r.OptArgs[s]; k != "" {
			return k
		}
	}
	return ""
}

func (r *resolved) names() []string { return append([]string{r.Name}, r.Aliases...) }

func (r *resolved) fn() string { return "_comp_" + strings.ReplaceAll(r.Name, "-", "_") }

func (r *resolved) verbNames() []string {
	var n []string
	for _, v := range r.verbs {
		n = append(n, v.Name)
	}
	return n
}

// kinds are the argument sources in use.
func (r *resolved) kinds() []string {
	set := map[string]bool{}
	for _, k := range r.VerbArgs {
		set[k] = true
	}
	for _, k := range r.OptArgs {
		set[k] = true
	}
	if r.Operand != "" {
		set[r.Operand] = true
	}
	delete(set, "file")
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Generate returns the three completion scripts for s, by shell.
func Generate(s Spec) (map[string]string, error) {
	r, err := resolve(s)
	if err != nil {
		return nil, err
	}
	return map[string]string{"bash": r.bash(), "zsh": r.zsh(), "fish": r.fish()}, nil
}

const generated = "Generated from the tool's own --help (internal/completion); do not edit.\n" +
	"# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/%s -run TestShippedCompletionsAreCurrent\n"

// A name list is read from a read-only command, silent and bounded when
// the daemon is not there. The tool itself answers for sessions, users
// and seats, so that an alias name works too.
const (
	svcCmd     = `timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//'`
	sessionCmd = `list-sessions --no-legend 2>/dev/null | awk '{print $1}'`
	userCmd    = `list-users --no-legend 2>/dev/null | awk '{print $2}'`
	seatCmd    = `list-seats --no-legend 2>/dev/null | awk '{print $1}'`
)

// toolCmd is the list command of a kind that the tool itself answers,
// with the tool's name as tool.
func toolCmd(kind, tool string) string {
	c := map[string]string{"session": sessionCmd, "user": userCmd, "seat": seatCmd}[kind]
	return "timeout 2 " + tool + " " + c
}

// bashWords is a fixed list for a bash script: each word single-quoted,
// so the script hands it over as written.
func bashWords(ws []string) string {
	q := make([]string, len(ws))
	for i, w := range ws {
		q[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

// The bash scripts do not pass words through compgen -W, which expands
// each word of its list: a service, session or user name such as
// $(cmd) or `cmd` would run as the user pressing Tab. Words are matched
// against $cur as strings; names are read a line each, so a name with
// a space stays one candidate, and are added shell-quoted (printf %q),
// so the word inserted on the command line is the name and nothing runs
// when the line does. compopt -o filenames would quote too, but also
// append a slash to a name that is a directory in the working directory.
func (r *resolved) bash() string {
	var b strings.Builder
	fn := r.fn()
	fmt.Fprintf(&b, "# bash completion for %s\n# "+generated, strings.Join(r.names(), ", "), r.Name)
	b.WriteString("# Source this file, or place it in the bash-completion directory.\n\n")
	fmt.Fprintf(&b, "# %s_words adds those of its arguments that begin with $cur.\n%s_words() {\n    local w\n"+
		"    for w in \"$@\"; do\n        [[ $w == \"$cur\"* ]] && COMPREPLY+=(\"$w\")\n    done\n    return 0\n}\n\n", fn, fn)
	kinds := r.kinds()
	if len(kinds) > 0 {
		fmt.Fprintf(&b, "# %s_lines adds each line of its input that begins with $cur, as typed\n"+
			"# or shell-quoted, shell-quoted: what is inserted is the name itself.\n%s_lines() {\n    local w q\n"+
			"    while IFS= read -r w || [[ -n $w ]]; do\n        [[ -n $w ]] || continue\n        printf -v q %%q \"$w\"\n"+
			"        [[ $w == \"$cur\"* || $q == \"$cur\"* ]] && COMPREPLY+=(\"$q\")\n    done\n    return 0\n}\n\n", fn, fn)
		fmt.Fprintf(&b, "%s_names() {\n    case \"$1\" in\n", fn)
		for _, k := range kinds {
			cmd := svcCmd
			if k != "service" {
				cmd = toolCmd(k, `"${COMP_WORDS[0]}"`)
			}
			fmt.Fprintf(&b, "        %s) %s ;;\n", k, cmd)
		}
		b.WriteString("    esac\n}\n\n")
	}
	names := func(k string) string { return fmt.Sprintf("%s_lines < <(%s_names %s)", fn, fn, k) }
	var words []string
	for _, o := range r.opts {
		words = append(words, o.words()...)
	}
	fmt.Fprintf(&b, "%s() {\n    local cur prev verb i n\n    COMPREPLY=()\n", fn)
	b.WriteString("    cur=\"${COMP_WORDS[COMP_CWORD]}\"\n    prev=\"${COMP_WORDS[COMP_CWORD-1]}\"\n")
	var arms strings.Builder
	for _, o := range r.opts {
		switch k := r.kindOf(o); k {
		case "":
		case "file":
			fmt.Fprintf(&arms, "        %s)\n            compopt -o filenames 2>/dev/null\n            mapfile -t COMPREPLY < <(compgen -f -- \"$cur\")\n            return 0 ;;\n", strings.Join(o.spellings(), "|"))
		default:
			fmt.Fprintf(&arms, "        %s)\n            %s\n            return 0 ;;\n", strings.Join(o.spellings(), "|"), names(k))
		}
	}
	if arms.Len() > 0 {
		b.WriteString("    case \"$prev\" in\n" + arms.String() + "    esac\n")
	}
	fmt.Fprintf(&b, "    if [[ \"$cur\" == -* ]]; then\n        %s_words %s\n", fn, bashWords(words))
	for _, w := range words {
		if strings.HasSuffix(w, "=") { // a lone "--opt=" takes its value next to it
			b.WriteString("        if [[ ${#COMPREPLY[@]} -eq 1 && \"${COMPREPLY[0]}\" == *= ]]; then\n            compopt -o nospace 2>/dev/null\n        fi\n")
			break
		}
	}
	b.WriteString("        return 0\n    fi\n")
	verbs := strings.Join(r.verbNames(), " ")
	switch {
	case len(r.verbs) == 0 && r.Operand != "":
		fmt.Fprintf(&b, "    %s\n", names(r.Operand))
	case len(r.verbs) > 0 && r.Operand != "":
		fmt.Fprintf(&b, "    n=0\n    for ((i=1; i < COMP_CWORD; i++)); do\n        [[ \"${COMP_WORDS[i]}\" == -* ]] || n=$((n+1))\n    done\n"+
			"    if [ \"$n\" -eq 0 ]; then\n        %s\n"+
			"    elif [ \"$n\" -eq 1 ]; then\n        %s_words %s\n    fi\n", names(r.Operand), fn, bashWords(r.verbNames()))
	case len(r.verbs) > 0:
		fmt.Fprintf(&b, "    verb=\n    for ((i=1; i < COMP_CWORD; i++)); do\n        case \" %s \" in\n            *\" ${COMP_WORDS[i]} \"*) verb=\"${COMP_WORDS[i]}\"; break ;;\n        esac\n    done\n", verbs)
		fmt.Fprintf(&b, "    if [ -z \"$verb\" ]; then\n        %s_words %s\n        return 0\n    fi\n", fn, bashWords(r.verbNames()))
		for _, k := range r.kinds() {
			var vs []string
			for _, v := range r.verbNames() {
				if r.VerbArgs[v] == k {
					vs = append(vs, v)
				}
			}
			if len(vs) > 0 {
				fmt.Fprintf(&b, "    case \"$verb\" in\n        %s)\n            %s ;;\n    esac\n", strings.Join(vs, "|"), names(k))
			}
		}
	}
	b.WriteString("}\n\n")
	b.WriteString("complete ")
	if len(r.verbs) == 0 && r.Operand == "" {
		b.WriteString("-o bashdefault -o default ")
	}
	fmt.Fprintf(&b, "-F %s %s\n", fn, strings.Join(r.names(), " "))
	return b.String()
}

// shq makes s safe inside zsh's and fish's single quotes.
func shq(s string) string {
	return strings.NewReplacer("'", "", `\`, "").Replace(s)
}

func (r *resolved) zsh() string {
	var b strings.Builder
	fn := r.fn()
	fmt.Fprintf(&b, "#compdef %s\n# zsh completion for %s\n# "+generated, strings.Join(r.names(), " "), strings.Join(r.names(), ", "), r.Name)
	b.WriteString("# Place in a directory in your $fpath, or source directly.\n\n")
	if kinds := r.kinds(); len(kinds) > 0 {
		fmt.Fprintf(&b, "%s_names() {\n    local -a names\n    case $1 in\n", fn)
		for _, k := range kinds {
			cmd := svcCmd
			if k != "service" {
				cmd = toolCmd(k, "$words[1]")
			}
			fmt.Fprintf(&b, "        %s) names=( ${(f)\"$(%s)\"} ) ;;\n", k, cmd)
		}
		b.WriteString("    esac\n    compadd -a names\n}\n\n")
	}
	fmt.Fprintf(&b, "%s() {\n    local -a opts verbs verbnames\n    local verb w n\n    opts=(\n", fn)
	for _, o := range r.opts {
		for _, w := range o.words() {
			fmt.Fprintf(&b, "        '%s:%s'\n", w, strings.ReplaceAll(shq(o.Desc), ":", `\:`))
		}
	}
	b.WriteString("    )\n")
	if len(r.verbs) > 0 {
		b.WriteString("    verbs=(\n")
		for _, v := range r.verbs {
			d := strings.ReplaceAll(shq(v.Desc), ":", `\:`)
			fmt.Fprintf(&b, "        '%s:%s'\n", v.Name, d)
		}
		fmt.Fprintf(&b, "    )\n    verbnames=( %s )\n", strings.Join(r.verbNames(), " "))
	}
	var arms strings.Builder
	for _, o := range r.opts {
		switch k := r.kindOf(o); k {
		case "":
		case "file":
			fmt.Fprintf(&arms, "        %s) _files; return ;;\n", strings.Join(o.spellings(), "|"))
		default:
			fmt.Fprintf(&arms, "        %s) %s_names %s; return ;;\n", strings.Join(o.spellings(), "|"), fn, k)
		}
	}
	if arms.Len() > 0 {
		b.WriteString("    case $words[CURRENT-1] in\n" + arms.String() + "    esac\n")
	}
	b.WriteString("    if [[ $PREFIX == -* ]]; then\n        _describe -t options option opts\n        return\n    fi\n")
	switch {
	case len(r.verbs) == 0 && r.Operand != "":
		fmt.Fprintf(&b, "    %s_names %s\n", fn, r.Operand)
	case len(r.verbs) > 0 && r.Operand != "":
		fmt.Fprintf(&b, "    n=0\n    for w in ${words[2,CURRENT-1]}; do\n        [[ $w == -* ]] || (( n++ ))\n    done\n"+
			"    if (( n == 0 )); then\n        %s_names %s\n    elif (( n == 1 )); then\n        _describe -t commands command verbs\n    fi\n", fn, r.Operand)
	case len(r.verbs) > 0:
		b.WriteString("    for w in ${words[2,CURRENT-1]}; do\n        if (( ${verbnames[(Ie)$w]} )); then verb=$w; break; fi\n    done\n")
		b.WriteString("    if [[ -z $verb ]]; then\n        _describe -t commands command verbs\n        return\n    fi\n")
		for _, k := range r.kinds() {
			var vs []string
			for _, v := range r.verbNames() {
				if r.VerbArgs[v] == k {
					vs = append(vs, v)
				}
			}
			if len(vs) > 0 {
				fmt.Fprintf(&b, "    case $verb in\n        %s) %s_names %s ;;\n    esac\n", strings.Join(vs, "|"), fn, k)
			}
		}
	default:
		b.WriteString("    _files\n")
	}
	fmt.Fprintf(&b, "}\n\n%s \"$@\"\n", fn)
	return b.String()
}

func (r *resolved) fish() string {
	var b strings.Builder
	fn := "_" + r.fn()
	fmt.Fprintf(&b, "# fish completion for %s\n# "+generated, strings.Join(r.names(), ", "), r.Name)
	b.WriteString("# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/\n\n")
	if kinds := r.kinds(); len(kinds) > 0 {
		fmt.Fprintf(&b, "function %s_names\n    switch $argv[1]\n", fn)
		for _, k := range kinds {
			if k == "service" {
				fmt.Fprintf(&b, "        case service\n            set -l ctl slinitctl\n            set -q SLINITCTL; and set ctl $SLINITCTL\n"+
					"            timeout 2 $ctl list 2>/dev/null | string replace -r '^\\[.*\\] ' '' | string replace -r ' \\(.*' '' | string match -rv '\\t'\n")
				continue
			}
			fmt.Fprintf(&b, "        case %s\n            set -l tool (commandline -opc)[1]\n            %s\n", k, toolCmd(k, "$tool"))
		}
		b.WriteString("    end\nend\n\n")
	}
	fmt.Fprintf(&b, "for __c in %s\n", strings.Join(r.names(), " "))
	if len(r.verbs) > 0 || r.Operand != "" {
		b.WriteString("    complete -c $__c -f\n")
	}
	for _, o := range r.opts {
		b.WriteString("    complete -c $__c")
		if o.Short != "" {
			b.WriteString(" -s " + o.Short[1:])
		}
		if o.Long != "" {
			b.WriteString(" -l " + o.Long[2:])
		}
		switch k := r.kindOf(o); k {
		case "":
		case "file":
			b.WriteString(" -rF")
		default:
			fmt.Fprintf(&b, " -rfa '(%s_names %s)'", fn, k)
		}
		if o.Desc != "" {
			b.WriteString(" -d '" + shq(o.Desc) + "'")
		}
		b.WriteString("\n")
	}
	verbCond := "__fish_use_subcommand"
	if r.Operand != "" && len(r.verbs) > 0 {
		verbCond = "test (count (commandline -opc)) -eq 2"
		fmt.Fprintf(&b, "    complete -c $__c -n 'test (count (commandline -opc)) -eq 1' -a '(%s_names %s)'\n", fn, r.Operand)
	} else if r.Operand != "" {
		fmt.Fprintf(&b, "    complete -c $__c -a '(%s_names %s)'\n", fn, r.Operand)
	}
	for _, v := range r.verbs {
		fmt.Fprintf(&b, "    complete -c $__c -n '%s' -a %s", verbCond, v.Name)
		if v.Desc != "" {
			b.WriteString(" -d '" + shq(v.Desc) + "'")
		}
		b.WriteString("\n")
	}
	for _, k := range r.kinds() {
		var vs []string
		for _, v := range r.verbNames() {
			if r.VerbArgs[v] == k {
				vs = append(vs, v)
			}
		}
		if len(vs) > 0 {
			fmt.Fprintf(&b, "    complete -c $__c -n '__fish_seen_subcommand_from %s' -a '(%s_names %s)'\n", strings.Join(vs, " "), fn, k)
		}
	}
	b.WriteString("end\n")
	return b.String()
}
