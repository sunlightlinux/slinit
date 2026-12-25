// slinit-escape escapes strings for use in unit and service instance
// names, as systemd-escape(1) does: the same options, the same output and
// the same refusals, so a script (dracut, e2scrub, an ExecStart= line)
// that builds "foo@$(systemd-escape -p /dev/sda1).service" gets the same
// name. Installed as systemd-escape too.
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/getopt"
	"github.com/sunlightlinux/slinit/pkg/unitname"
)

var version = "dev"

type action int

const (
	actEscape action = iota
	actUnescape
	actMangle
)

type options struct {
	action   action
	suffix   string
	template string
	path     bool
	instance bool
	stdin    bool
	args     []string
}

const usage = `%s [OPTIONS...] [NAME...]

Escape strings for usage in systemd unit names.

  -h --help               Show this help
     --version            Show package version
     --suffix=SUFFIX      Unit suffix to append to escaped strings
     --template=TEMPLATE  Insert strings as instance into template
     --instance           With --unescape, show just the instance part
  -u --unescape           Unescape strings
  -m --mangle             Mangle strings
  -p --path               When escaping/unescaping assume the string is a path
     --stdin              Read strings from standard input
`

// errUsage is an error already reported, the exit status 1.
var errUsage = errors.New("usage")

func fail(stderr io.Writer, format string, a ...any) error {
	fmt.Fprintf(stderr, format+"\n", a...)
	return errUsage
}

var escapeOptions = []getopt.Option{
	{Long: "help", Short: 'h'},
	{Long: "version"},
	{Long: "suffix", Arg: getopt.RequiredArg},
	{Long: "template", Arg: getopt.RequiredArg},
	{Long: "stdin"},
	{Long: "instance"},
	{Long: "unescape", Short: 'u'},
	{Long: "mangle", Short: 'm'},
	{Long: "path", Short: 'p'},
}

// parse reads the command line as systemd-escape does, with glibc's
// getopt_long (pkg/getopt): each option acted on in turn, so a --help
// before a bad option still prints the help. done is true for --help and
// --version, which print and succeed.
func parse(argv []string, stdout, stderr io.Writer) (o options, done bool, err error) {
	prog := "slinit-escape"
	found, rest, perr := getopt.Parse(prog, argv, escapeOptions)
	for _, f := range found {
		switch f.Name {
		case "help":
			fmt.Fprintf(stdout, usage, prog)
			return o, true, nil
		case "version":
			fmt.Fprintf(stdout, "slinit-escape %s\n", version)
			return o, true, nil
		case "suffix":
			if !unitname.IsType(f.Value) {
				return o, false, fail(stderr, "Invalid unit suffix type \"%s\".", f.Value)
			}
			o.suffix = f.Value
		case "template":
			if !unitname.IsValid(f.Value, unitname.Template) {
				return o, false, fail(stderr, "Template name %s is not valid.", f.Value)
			}
			o.template = f.Value
		case "stdin":
			o.stdin = true
		case "instance":
			o.instance = true
		case "unescape":
			o.action = actUnescape
		case "mangle":
			o.action = actMangle
		case "path":
			o.path = true
		}
	}
	if perr != nil {
		return o, false, fail(stderr, "%s", perr)
	}
	o.args = rest

	switch {
	case o.stdin && len(o.args) > 0:
		return o, false, fail(stderr, "--stdin may not be combined with arguments.")
	case !o.stdin && len(o.args) == 0:
		return o, false, fail(stderr, "Not enough arguments.")
	case o.template != "" && o.suffix != "":
		return o, false, fail(stderr, "--suffix= and --template= may not be combined.")
	case (o.template != "" || o.suffix != "") && o.action == actMangle:
		return o, false, fail(stderr, "--suffix= and --template= are not compatible with --mangle.")
	case o.suffix != "" && o.action == actUnescape:
		return o, false, fail(stderr, "--suffix is not compatible with --unescape.")
	case o.path && o.action == actMangle:
		return o, false, fail(stderr, "--path may not be combined with --mangle.")
	case o.instance && o.action != actUnescape:
		return o, false, fail(stderr, "--instance must be used in conjunction with --unescape.")
	case o.instance && o.template != "":
		return o, false, fail(stderr, "--instance may not be combined with --template.")
	}
	return o, false, nil
}

// one is escape-tool.c's process_one.
func one(o options, input string, stderr io.Writer) (string, error) {
	switch o.action {
	case actEscape:
		var e string
		if o.path {
			var err error
			e, err = unitname.PathEscape(input)
			if err != nil {
				switch {
				case !unitname.PathIsValid(input):
					return "", fail(stderr, "Input '%s' is not a valid file system path, failed to escape.", input)
				case !strings.HasPrefix(input, "/"):
					return "", fail(stderr, "Input '%s' is not an absolute file system path, failed to escape.", input)
				case !unitname.PathIsNormalized(input):
					return "", fail(stderr, "Input '%s' is not a normalized file system path, failed to escape.", input)
				}
				return "", fail(stderr, "Failed to escape string: Invalid argument")
			}
			// Escaped, but not reversibly.
			if !unitname.PathIsValid(input) {
				fmt.Fprintf(stderr, "Input '%s' is not a valid file system path, escaping is likely not going to be reversible.\n", input)
			} else if !strings.HasPrefix(input, "/") {
				fmt.Fprintf(stderr, "Input '%s' is not an absolute file system path, escaping is likely not going to be reversible.\n", input)
			}
		} else {
			e = unitname.Escape(input)
		}
		switch {
		case o.template != "":
			x, err := unitname.ReplaceInstance(o.template, e)
			if err != nil {
				return "", fail(stderr, "Failed to replace instance: Invalid argument")
			}
			e = x
		case o.suffix != "":
			e += "." + o.suffix
		}
		return e, nil

	case actUnescape:
		name := input
		if o.template != "" || o.instance {
			inst, _, err := unitname.InstanceOf(input)
			if err != nil {
				return "", fail(stderr, "Failed to extract instance: Invalid argument")
			}
			if inst == "" {
				return "", fail(stderr, "Unit %s is missing the instance name.", input)
			}
			tmpl, err := unitname.TemplateOf(input)
			if err != nil {
				return "", fail(stderr, "Failed to extract template: Invalid argument")
			}
			if o.template != "" && o.template != tmpl {
				return "", fail(stderr, "Unit %s template %s does not match specified template %s.", input, tmpl, o.template)
			}
			name = inst
		}
		var (
			e   string
			err error
		)
		if o.path {
			e, err = unitname.PathUnescape(name)
		} else {
			e, err = unitname.Unescape(name)
		}
		if err != nil {
			return "", fail(stderr, "Failed to unescape string: Invalid argument")
		}
		return e, nil

	default:
		e, _, err := unitname.Mangle(input)
		if err != nil {
			return "", fail(stderr, "Failed to mangle name: Invalid argument")
		}
		return e, nil
	}
}

// run is escape-tool.c's run: the arguments' results on one line,
// separated by spaces; with --stdin, one result per line read.
func run(argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	o, done, err := parse(argv, stdout, stderr)
	if done {
		return 0
	}
	if err != nil {
		return 1
	}
	if o.stdin {
		sc := bufio.NewScanner(stdin)
		sc.Buffer(make([]byte, 64*1024), longLineMax)
		sc.Split(splitLines)
		for sc.Scan() {
			e, err := one(o, sc.Text(), stderr)
			if err != nil {
				return 1
			}
			fmt.Fprintln(stdout, e)
		}
		if err := sc.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				fmt.Fprintln(stderr, "Input line from standard input is too long, refusing.")
			} else {
				fmt.Fprintf(stderr, "Failed to read from standard input: %v\n", err)
			}
			return 1
		}
		return 0
	}
	// Each result as it is made, so a failure leaves what came before it
	// and no newline, as systemd-escape does.
	for i, a := range o.args {
		e, err := one(o, a, stderr)
		if err != nil {
			return 1
		}
		if i > 0 {
			fmt.Fprint(stdout, " ")
		}
		fmt.Fprint(stdout, e)
	}
	fmt.Fprintln(stdout)
	return 0
}

// longLineMax is systemd's LONG_LINE_MAX.
const longLineMax = 1 << 20

// splitLines ends a line where systemd's read_line_full does: at a run
// of end-of-line characters ("\n", "\r", NUL) in which each kind comes
// at most once and a NUL comes last, so "\r\n", "\n\r", "\n\0" and
// "\r\n\0" are one line end, and "\n\n" two.
func splitLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, c := range data {
		if c != '\n' && c != '\r' && c != 0 {
			continue
		}
		seen := map[byte]bool{}
		j := i
		for ; j < len(data); j++ {
			d := data[j]
			if (d != '\n' && d != '\r' && d != 0) || seen[d] {
				break
			}
			seen[d] = true
			if d == 0 {
				j++
				break
			}
		}
		if j == len(data) && !atEOF && !seen[0] {
			return 0, nil, nil // the end may run on into what comes next
		}
		return j, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func main() {
	var stdout util.Stdout
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Fprintf(&stdout, "slinit-escape %s\n", version)
		stdout.Exit("slinit-escape", 0)
	}
	stdout.Exit("slinit-escape", run(os.Args[1:], os.Stdin, &stdout, os.Stderr))
}
