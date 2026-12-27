// set.go — setter handlers for `hostname` and the simple machine-info
// keys (icon-name, chassis, deployment, location).
//
// Scope rules (systemd hostnamectl parity):
//   - --transient   : sethostname(2) only, no on-disk change
//   - --static      : /etc/hostname only, no kernel touch
//   - --pretty      : /etc/machine-info PRETTY_HOSTNAME only
//   - no flag       : do all three (kernel + /etc/hostname + pretty),
//                     though PRETTY_HOSTNAME is only touched if the
//                     new name differs from the "auto pretty" that
//                     would be inferred otherwise.
//
// The simple fields (icon-name / chassis / deployment / location)
// only touch /etc/machine-info; no scope flags apply.

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/hostname"
)

// runHostname implements `hostnamectl hostname [NAME]`. No args → print
// the effective name (kernel view), or the one a scope flag names. With an
// arg, set it per scope.
func runHostname(out io.Writer, opts options) error {
	if len(opts.args) == 0 {
		return printName(out, opts.scope)
	}
	name := opts.args[0]

	sc := opts.scope
	if !sc.any() {
		sc = sc.all()
	}

	// Static and transient names must be valid POSIX hostnames.
	if sc.has(scopeStatic) || sc.has(scopeTransient) {
		if err := validateHostname(name); err != nil {
			return err
		}
	}

	if sc.has(scopePretty) && name != "" && !hostname.SafeString(name, false) {
		return fmt.Errorf("invalid pretty hostname %q", name)
	}

	if sc.has(scopeTransient) {
		if err := unix.Sethostname([]byte(name)); err != nil {
			return fmt.Errorf("sethostname: %w", err)
		}
	}
	if sc.has(scopeStatic) {
		if err := hostname.WriteAtomic(hostname.HostnamePath, []byte(name+"\n"), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", hostname.HostnamePath, err)
		}
	}
	if sc.has(scopePretty) {
		mi, err := hostname.LoadMachineInfo()
		if err != nil {
			return err
		}
		mi.Set("PRETTY_HOSTNAME", name)
		if err := mi.Save(); err != nil {
			return err
		}
	}
	return nil
}

// printName prints one name: the static or the pretty one with that flag,
// else the kernel's. More than one flag is an error, as in systemd.
func printName(out io.Writer, sc scope) error {
	switch sc {
	case 0, scopeTransient:
		var uname unix.Utsname
		if err := unix.Uname(&uname); err != nil {
			return fmt.Errorf("uname: %w", err)
		}
		fmt.Fprintln(out, cstring(uname.Nodename[:]))
	case scopeStatic:
		fmt.Fprintln(out, hostname.ReadStatic())
	case scopePretty:
		mi, err := hostname.LoadMachineInfo()
		if err != nil {
			return err
		}
		fmt.Fprintln(out, mi.Get("PRETTY_HOSTNAME"))
	default:
		return errors.New("cannot query more than one name type at a time")
	}
	return nil
}

// validField says what slinit-hostnamed takes for a machine-info key.
func validField(key, v string) bool {
	switch key {
	case "ICON_NAME":
		return hostname.SafeString(v, true)
	case "DEPLOYMENT":
		return hostname.ValidDeployment(v)
	}
	return hostname.SafeString(v, false)
}

// runSimpleField implements the icon-name / chassis / deployment /
// location subcommands: no arg → print, one arg → set (empty string
// clears the field).
func runSimpleField(out io.Writer, key string, opts options) error {
	mi, err := hostname.LoadMachineInfo()
	if err != nil {
		return err
	}
	if len(opts.args) == 0 {
		v := mi.Get(key)
		// Chassis auto-detects when unset.
		if v == "" && key == "CHASSIS" {
			v = hostname.DetectChassis()
		}
		fmt.Fprintln(out, v)
		return nil
	}
	value := opts.args[0]
	if key == "CHASSIS" && value != "" {
		if !hostname.ValidChassis(value) {
			return fmt.Errorf("invalid chassis %q (want: desktop|laptop|convertible|server|tablet|handset|watch|embedded|vm|container)", value)
		}
	}
	if value != "" && !validField(key, value) {
		return fmt.Errorf("invalid %s %q", strings.ToLower(strings.ReplaceAll(key, "_", " ")), value)
	}
	mi.Set(key, value)
	return mi.Save()
}

// validateHostname enforces the RFC 1123 subset systemd-hostnamed uses:
// 1..64 chars, alnum + '-' + '.', not starting/ending with '-' or '.',
// no consecutive dots. `localhost` and empty are rejected as well.
func validateHostname(name string) error {
	if name == "" {
		return errors.New("hostname is empty")
	}
	if len(name) > 64 {
		return fmt.Errorf("hostname %q exceeds 64 characters", name)
	}
	if name == "localhost" || strings.HasPrefix(name, "localhost.") {
		return fmt.Errorf("refusing to set hostname to %q", name)
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '.':
			if i == 0 || i == len(name)-1 {
				return fmt.Errorf("hostname %q cannot start or end with %q", name, r)
			}
		default:
			return fmt.Errorf("hostname %q contains invalid character %q", name, r)
		}
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("hostname %q contains consecutive dots", name)
	}
	return nil
}

// runTags implements `hostnamectl tags [TAG...]`: no argument prints the
// machine tags, colon-separated; arguments set them. As systemd's, an
// argument with a leading '+' adds its (colon-separated) tags and one
// with '-' removes those that match a glob; plain arguments
// replace the whole list (an empty one clears it), and the two kinds may
// not be mixed.
func runTags(out io.Writer, opts options) error {
	mi, err := hostname.LoadMachineInfo()
	if err != nil {
		return err
	}
	cur := hostname.ParseTags(mi.Get("TAGS"))
	if opts.apply {
		if len(opts.args) > 0 {
			return errors.New("tags --apply takes no tags")
		}
		next, err := hostname.ApplyTagsConfig(cur, func(msg string) {
			fmt.Fprintf(os.Stderr, "hostnamectl: %s\n", msg)
		})
		if err != nil || slices.Equal(next, cur) {
			return err
		}
		mi.Set("TAGS", strings.Join(next, ":"))
		return mi.Save()
	}
	if len(opts.args) == 0 {
		fmt.Fprintln(out, strings.Join(cur, ":"))
		return nil
	}
	var plain, add, remove []string
	prefixed, unprefixed := false, false
	for _, a := range opts.args {
		dest := &plain
		switch {
		case strings.HasPrefix(a, "+"):
			dest, a, prefixed = &add, a[1:], true
		case strings.HasPrefix(a, "-"):
			dest, a, prefixed = &remove, a[1:], true
		default:
			unprefixed = true
		}
		for _, t := range strings.Split(a, ":") {
			if t != "" {
				*dest = append(*dest, t)
			}
		}
	}
	if prefixed && unprefixed {
		return errors.New("plain tags may not be combined with '+'/'-' prefixed tags")
	}
	next := plain
	if prefixed {
		next = append(hostname.RemoveTags(cur, remove), add...)
	}
	norm, err := hostname.NormalizeTags(next)
	if err != nil {
		return err
	}
	mi.Set("TAGS", strings.Join(norm, ":"))
	return mi.Save()
}
