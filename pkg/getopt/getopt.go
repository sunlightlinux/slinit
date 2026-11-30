// Package getopt parses a command line as glibc's getopt_long does, for
// the commands that stand in for a systemd tool and must take what it
// takes: options anywhere among the arguments (permuted to the front),
// "--" ending them, short options combined ("-up") or with their value
// attached ("-tmasked"), and a long option abbreviated to any unique
// prefix ("--unesc"). The errors are glibc's, and parsing stops at the
// first, as systemd's tools stop.
package getopt

import (
	"fmt"
	"sort"
	"strings"
)

// ArgMode says whether an option takes a value.
type ArgMode int

const (
	NoArg ArgMode = iota
	RequiredArg
	OptionalArg // --name[=value]; a short one only attached
)

// Option is one option a command takes; Long or Short may be empty.
type Option struct {
	Long  string
	Short byte
	Arg   ArgMode
}

// Opt is one option found: its long name (or the short letter when it has
// none), its value, and whether it was given one.
type Opt struct {
	Name     string
	Value    string
	HasValue bool
}

// Parse returns the options in the order they came, the other arguments,
// and the first error, as glibc would have printed it after prog.
func Parse(prog string, args []string, options []Option) (opts []Opt, rest []string, err error) {
	name := func(o Option) string {
		if o.Long != "" {
			return o.Long
		}
		return string(o.Short)
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			rest = append(rest, args[i+1:]...)
			return opts, rest, nil

		case strings.HasPrefix(a, "--"):
			word, val, hasVal := strings.Cut(a[2:], "=")
			o, e := matchLong(prog, word, options)
			if e != nil {
				return opts, rest, e
			}
			switch o.Arg {
			case NoArg:
				if hasVal {
					return opts, rest, fmt.Errorf("%s: option '--%s' doesn't allow an argument", prog, o.Long)
				}
			case RequiredArg:
				if !hasVal {
					if i+1 >= len(args) {
						return opts, rest, fmt.Errorf("%s: option '--%s' requires an argument", prog, o.Long)
					}
					i++
					val, hasVal = args[i], true
				}
			}
			opts = append(opts, Opt{Name: name(o), Value: val, HasValue: hasVal})

		case strings.HasPrefix(a, "-") && a != "-":
			for j := 1; j < len(a); j++ {
				o, ok := matchShort(a[j], options)
				if !ok {
					return opts, rest, fmt.Errorf("%s: invalid option -- '%c'", prog, a[j])
				}
				if o.Arg == NoArg {
					opts = append(opts, Opt{Name: name(o)})
					continue
				}
				if j+1 < len(a) {
					opts = append(opts, Opt{Name: name(o), Value: a[j+1:], HasValue: true})
					break
				}
				if o.Arg == OptionalArg {
					opts = append(opts, Opt{Name: name(o)})
					break
				}
				if i+1 >= len(args) {
					return opts, rest, fmt.Errorf("%s: option requires an argument -- '%c'", prog, a[j])
				}
				i++
				opts = append(opts, Opt{Name: name(o), Value: args[i], HasValue: true})
			}

		default:
			rest = append(rest, a)
		}
	}
	return opts, rest, nil
}

func matchShort(c byte, options []Option) (Option, bool) {
	for _, o := range options {
		if o.Short != 0 && o.Short == c {
			return o, true
		}
	}
	return Option{}, false
}

// matchLong finds an option by its name or a prefix of it that names one
// option alone, as getopt_long does.
func matchLong(prog, word string, options []Option) (Option, error) {
	var cands []Option
	for _, o := range options {
		if o.Long == "" {
			continue
		}
		if o.Long == word {
			return o, nil
		}
		if word != "" && strings.HasPrefix(o.Long, word) {
			cands = append(cands, o)
		}
	}
	switch len(cands) {
	case 0:
		return Option{}, fmt.Errorf("%s: unrecognized option '--%s'", prog, word)
	case 1:
		return cands[0], nil
	}
	names := make([]string, len(cands))
	for i, c := range cands {
		names[i] = "'--" + c.Long + "'"
	}
	sort.Strings(names)
	return Option{}, fmt.Errorf("%s: option '--%s' is ambiguous; possibilities: %s", prog, word, strings.Join(names, " "))
}
