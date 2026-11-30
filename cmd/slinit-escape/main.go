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

// parse reads the command line as getopt_long does: options anywhere
// among the strings, "--" ending them, short ones combinable (-up).
// done is true for --help and --version, which print and succeed.
func parse(argv []string, stdout, stderr io.Writer) (o options, done bool, err error) {
	prog := "slinit-escape"
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			o.args = append(o.args, argv[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "--") {
			name, val, hasVal := strings.Cut(a[2:], "=")
			needVal := func() (string, error) {
				if hasVal {
					return val, nil
				}
				if i+1 >= len(argv) {
					return "", fail(stderr, "%s: option '--%s' requires an argument", prog, name)
				}
				i++
				return argv[i], nil
			}
			switch name {
			case "help":
				fmt.Fprintf(stdout, usage, prog)
				return o, true, nil
			case "version":
				fmt.Fprintf(stdout, "slinit-escape %s\n", version)
				return o, true, nil
			case "suffix":
				v, err := needVal()
				if err != nil {
					return o, false, err
				}
				if !unitname.IsType(v) {
					return o, false, fail(stderr, "Invalid unit suffix type \"%s\".", v)
				}
				o.suffix = v
			case "template":
				v, err := needVal()
				if err != nil {
					return o, false, err
				}
				if !unitname.IsValid(v, unitname.Template) {
					return o, false, fail(stderr, "Template name %s is not valid.", v)
				}
				o.template = v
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
			default:
				return o, false, fail(stderr, "%s: unrecognized option '%s'", prog, a)
			}
			if hasVal && (name == "stdin" || name == "instance" || name == "unescape" || name == "mangle" || name == "path") {
				return o, false, fail(stderr, "%s: option '--%s' doesn't allow an argument", prog, name)
			}
			continue
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			for _, c := range a[1:] {
				switch c {
				case 'h':
					fmt.Fprintf(stdout, usage, prog)
					return o, true, nil
				case 'u':
					o.action = actUnescape
				case 'm':
					o.action = actMangle
				case 'p':
					o.path = true
				default:
					return o, false, fail(stderr, "%s: invalid option -- '%c'", prog, c)
				}
			}
			continue
		}
		o.args = append(o.args, a)
	}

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

// splitLines ends a line where systemd's read_line does: at "\n",
// "\r\n", "\r" or a NUL.
func splitLines(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, c := range data {
		switch c {
		case '\n', 0:
			return i + 1, data[:i], nil
		case '\r':
			if i+1 < len(data) {
				if data[i+1] == '\n' {
					return i + 2, data[:i], nil
				}
				return i + 1, data[:i], nil
			}
			if atEOF {
				return i + 1, data[:i], nil
			}
			return 0, nil, nil // a "\n" may follow
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-escape %s\n", version)
		return
	}
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
