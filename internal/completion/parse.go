// Package completion makes the shell completions of slinit's companion
// tools (everything but slinitctl, whose completions come from its own
// command table) from what the tools themselves say: the --help text of
// a hand-rolled parser, the flag registrations of a Go flag program.
// Each tool's test calls Check, which fails when a shipped file under
// completions/ is not what the tool's current help produces, so a new
// option or verb cannot be forgotten.
package completion

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
)

// Opt is one option: either spelling may be empty, not both.
type Opt struct {
	Short string // "-n"
	Long  string // "--lines"
	Eq    bool   // written --long=VALUE; a value after a space is not marked
	Desc  string
}

// Verb is a command word.
type Verb struct{ Name, Desc string }

var (
	commandsHeading = regexp.MustCompile(`(?i)\bcommands\b.*:$`)
	verbWord        = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	argWord         = regexp.MustCompile(`^(<[^>]+>|\[[^\]]+\]|[A-Z][A-Z0-9_|.\[\]-]*)$`)
	shortName       = regexp.MustCompile(`^-[A-Za-z0-9]$`)
	longName        = regexp.MustCompile(`^--[a-z0-9][a-z0-9-]*$`)
)

// ParseHelp reads the options and verbs out of a tool's --help text.
// What it recognises: indented lines that start with an option
// ("-n, --lines=N  desc", "-l|--list", "-h --help"); indented lines in a
// section whose unindented heading says "commands", whose first word is
// the verb; indented synopsis lines "TOOL verb ..." and "TOOL -x ..."; an
// "Actions: a, b" line. A section headed "Not supported" is skipped:
// those are accepted and rejected.
func ParseHelp(tool, text string) ([]Opt, []Verb) {
	var opts []Opt
	var verbs []Verb
	lines := strings.Split(text, "\n")
	var inCommands, skip bool
	for i, line := range lines {
		trim := strings.TrimLeft(line, " \t")
		if trim == "" {
			continue
		}
		indent := len(line) - len(trim)
		if indent == 0 {
			skip = strings.HasPrefix(line, "Not supported")
			inCommands = commandsHeading.MatchString(line)
			if rest, ok := strings.CutPrefix(line, "Actions:"); ok {
				for _, a := range strings.Split(rest, ",") {
					if a = strings.TrimSpace(a); verbWord.MatchString(a) {
						verbs = append(verbs, Verb{Name: a})
					}
				}
			}
			continue
		}
		if skip {
			continue
		}
		f := strings.Fields(trim)
		synopsis := f[0] == tool
		if synopsis {
			f = f[1:]
			if len(f) == 0 {
				continue
			}
		}
		switch {
		case (synopsis && !strings.HasPrefix(strings.Join(f[1:], " "), "#") || inCommands && indent <= 4) && verbWord.MatchString(f[0]):
			v := Verb{Name: f[0], Desc: strings.Join(dropArgs(f[1:]), " ")}
			if v.Desc == "" && i+1 < len(lines) { // the text on the next line
				if next := strings.TrimLeft(lines[i+1], " \t"); len(lines[i+1])-len(next) > indent {
					v.Desc = next
				}
			}
			verbs = append(verbs, v)
		case strings.HasPrefix(f[0], "-"):
			if o, ok := parseOptLine(f); ok {
				opts = append(opts, o)
			}
		}
	}
	return opts, verbs
}

// dropArgs removes the argument placeholders a synopsis puts first.
func dropArgs(f []string) []string {
	for len(f) > 0 && argWord.MatchString(f[0]) {
		f = f[1:]
	}
	return f
}

// parseOptLine reads "-n, --lines=N  text" (already split in words).
func parseOptLine(f []string) (Opt, bool) {
	var o Opt
	i, lastWasOpt := 0, false
	for ; i < len(f); i++ {
		tok := strings.TrimSuffix(f[i], ",")
		// Not preceded by a comma, a second long option starts the
		// text: "--smart-x-var  --x-var only when ...".
		if o.Long != "" && strings.HasPrefix(tok, "--") && !strings.HasSuffix(f[i-1], ",") {
			break
		}
		if strings.HasPrefix(tok, "-") {
			alts := []string{tok}
			if !strings.ContainsAny(tok, "=[") { // -l|--list, but not --diff[=1|0]
				alts = strings.Split(tok, "|")
			}
			for _, alt := range alts {
				name, _, hasValue := strings.Cut(alt, "=")
				if name, _, _ = strings.Cut(name, "["); shortName.MatchString(name) {
					o.Short = name
				} else if longName.MatchString(name) {
					o.Long = name
				} else {
					return Opt{}, false
				}
				if hasValue {
					o.Eq = true
				}
			}
			lastWasOpt = true
			continue
		}
		if lastWasOpt && argWord.MatchString(tok) {
			lastWasOpt = false
			continue
		}
		break
	}
	o.Desc = strings.Join(f[i:], " ")
	return o, o.Short != "" || o.Long != ""
}

// flagReceivers are the receivers a tool registers its flags on.
var flagReceivers = map[string]bool{"flag": true, "fs": true}

// FlagsFromSource returns the flags that the Go files of dir register
// with the flag package (flag.String, fs.BoolVar, flag.Var ...), for
// programs whose flags are made inside main and so cannot be asked.
// Test files are not read.
func FlagsFromSource(dir string) ([]Opt, error) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, dir, func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		return nil, err
	}
	var opts []Opt
	for _, p := range pkgs {
		for _, file := range p.Files {
			ast.Inspect(file, func(n ast.Node) bool {
				// --version is mostly compared by hand, before the flags.
				if l, ok := n.(*ast.BasicLit); ok && l.Value == `"--version"` {
					opts = append(opts, Opt{Long: "--version", Desc: "print the version"})
				}
				if c, ok := n.(*ast.CallExpr); ok {
					if o, ok := flagCall(c); ok {
						opts = append(opts, o)
					}
				}
				return true
			})
		}
	}
	return opts, nil
}

// flagCall is the flag a call registers, if it is one: NAME-first for
// flag.Bool(name, def, usage), second for flag.BoolVar(&v, name, def,
// usage) and flag.Var(&v, name, usage).
func flagCall(c *ast.CallExpr) (Opt, bool) {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return Opt{}, false
	}
	if recv, ok := sel.X.(*ast.Ident); !ok || !flagReceivers[recv.Name] {
		return Opt{}, false
	}
	m := sel.Sel.Name
	at, want := 0, 3
	if strings.HasSuffix(m, "Var") {
		at, want = 1, 4
		if m == "Var" {
			want = 3
		}
	} else if m != "Bool" && m != "String" && m != "Int" && m != "Int64" && m != "Uint" && m != "Float64" && m != "Duration" {
		return Opt{}, false
	}
	if len(c.Args) != want {
		return Opt{}, false
	}
	lit, ok := c.Args[at].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return Opt{}, false
	}
	name, _ := strconv.Unquote(lit.Value)
	o := Opt{Eq: !strings.HasPrefix(m, "Bool")} // the flag package takes --name=value too
	if len(name) == 1 {
		o.Short = "-" + name
	} else {
		o.Long = "--" + name
	}
	// The description: the first string of the usage argument.
	ast.Inspect(c.Args[want-1], func(n ast.Node) bool {
		if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING && o.Desc == "" {
			s, _ := strconv.Unquote(l.Value)
			o.Desc, _, _ = strings.Cut(s, "\n")
		}
		return true
	})
	return o, true
}
