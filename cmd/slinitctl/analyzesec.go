package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/secscore"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// analyzeSecOpts are analyze security's options; the other analyze
// subcommands refuse them.
var analyzeSecOpts = []cmdOpt{
	{names: "--json", arg: "MODE", help: "security, restart-delays: print JSON: pretty, short or off"},
	{names: "-j", help: "security, restart-delays: --json=pretty on a terminal, short otherwise"},
	{names: "--threshold", arg: "N", help: "security: fail when an exposure is above N tenths (0-100)"},
}

// analyzeOptOwner names the analyze subcommand an option is for.
func analyzeOptOwner(opt string) string {
	name, _, _ := strings.Cut(opt, "=")
	for _, o := range analyzeSecOpts {
		if ok, _ := o.matches(name); ok {
			return "security"
		}
	}
	return "calendar"
}

// newAnalyzeLoader is a loader over the directories the instance
// addressed loads from, with its systemd and init.d fallbacks and its
// conf.d overlays, to read descriptions as it would. Nothing is loaded.
func newAnalyzeLoader(dirs []string, userScope bool) *config.DirLoader {
	dl := config.NewDirLoader(service.NewServiceSet(logging.New(logging.LevelError)), dirs)
	dl.EnableDefaultFallbackDirs(config.CurrentManagerScope(userScope))
	if overlayDir != "" {
		dl.SetOverlayDirs([]string{overlayDir})
	} else {
		dl.SetOverlayDirs(nil)
	}
	return dl
}

// secView is a service as analyze security --json gives it; checks
// only when services were named.
type secView struct {
	Name     string         `json:"name"`
	Path     string         `json:"path,omitempty"`
	Exposure float64        `json:"exposure"`
	Level    string         `json:"level"`
	Checks   []secCheckView `json:"checks,omitempty"`
}

// secCheckView is one check. ok, badness and exposure are left out of
// a check that does not apply to the service.
type secCheckView struct {
	ID          string   `json:"id"`
	Settings    []string `json:"settings"`
	Description string   `json:"description,omitempty"`
	OK          *bool    `json:"ok,omitempty"`
	Weight      uint64   `json:"weight"`
	Badness     *uint64  `json:"badness,omitempty"`
	Range       uint64   `json:"range"`
	Exposure    *float64 `json:"exposure,omitempty"`
}

// cmdAnalyzeSecurity is systemd-analyze security for the descriptions
// on disk: with names, each one's checks and overall exposure; without,
// one line for every service in the loader's directories. The exit
// status is 1 when a service cannot be read or one's exposure is above
// --threshold, 2 for a usage error.
func cmdAnalyzeSecurity(w, errw io.Writer, args []string, dl *config.DirLoader) int {
	usage := func(format string, a ...any) int {
		fmt.Fprintf(errw, "slinitctl: analyze security: "+format+"\n", a...)
		return exitUsage
	}
	mode, args, err := parseJSONFlag(args)
	if err != nil {
		return usage("%v", err)
	}
	threshold := uint64(100)
	var names []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		v, joined := strings.CutPrefix(a, "--threshold=")
		if a == "--threshold" {
			if i+1 >= len(args) {
				return usage("--threshold requires a value (0-100)")
			}
			i++
			v, joined = args[i], true
		}
		if !joined {
			names = append(names, a)
			continue
		}
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil || n > 100 {
			return usage("--threshold must be a whole number of tenths from 0 to 100 (50 is 5.0), not %q", v)
		}
		threshold = n
	}

	overview := len(names) == 0
	if overview {
		names = descriptionNames(dl.ServiceDirs())
	}
	rc := 0
	type scored struct {
		name, path string
		a          secscore.Assessment
	}
	var all []scored
	for _, n := range names {
		desc, path, err := dl.Description(n)
		if err == nil && (desc.Type == service.TypeInternal || desc.Type == service.TypeTriggered) {
			if overview {
				continue
			}
			err = fmt.Errorf("type = %s runs no process of its own to confine", desc.Type)
		}
		if err != nil {
			fmt.Fprintf(errw, "slinitctl: analyze security %s: %v\n", n, err)
			rc = 1
			continue
		}
		all = append(all, scored{n, path, secscore.Assess(desc, dl.Scope().IsUser())})
	}

	if mode != "" {
		out := []secView{}
		for _, s := range all {
			v := secView{Name: s.name, Path: s.path, Exposure: float64(s.a.Exposure) / 10, Level: s.a.Level}
			if !overview {
				for _, r := range s.a.Checks {
					c := secCheckView{ID: r.ID, Settings: r.Settings, Description: r.Description, Weight: r.Weight, Range: r.Range}
					if !r.NA {
						ok, b, e := r.Badness == 0, r.Badness, float64(r.Exposure)/10
						c.OK, c.Badness, c.Exposure = &ok, &b, &e
					}
					v.Checks = append(v.Checks, c)
				}
			}
			out = append(out, v)
		}
		if err := writeJSON(w, mode, out); err != nil {
			fmt.Fprintf(errw, "slinitctl: analyze security: %v\n", err)
			rc = 1
		}
	} else if overview {
		width := len("SERVICE")
		for _, s := range all {
			width = max(width, len(s.name))
		}
		fmt.Fprintf(w, "%-*s %8s %s\n", width, "SERVICE", "EXPOSURE", "LEVEL")
		for _, s := range all {
			fmt.Fprintf(w, "%-*s %8s %s\n", width, s.name, tenths(s.a.Exposure), s.a.Level)
		}
	} else {
		for i, s := range all {
			if i > 0 {
				fmt.Fprintln(w)
			}
			writeSecDetail(w, s.name, s.a)
		}
	}

	for _, s := range all {
		if s.a.Exposure > threshold {
			fmt.Fprintf(errw, "slinitctl: analyze security: %s: exposure %s is above the threshold %s\n",
				s.name, tenths(s.a.Exposure), tenths(threshold))
			rc = 1
		}
	}
	return rc
}

// writeSecDetail is one service's table and overall line, as
// systemd-analyze security prints them.
func writeSecDetail(w io.Writer, name string, a secscore.Assessment) {
	good, bad, arrow := "+", "-", "->"
	if utf8Locale() {
		good, bad, arrow = "✓", "✗", "→"
	}
	// Widths in characters: "…" is one column and three bytes.
	idW, setW, descW := len("CHECK"), len("SETTING"), len("DESCRIPTION")
	for _, r := range a.Checks {
		idW = max(idW, utf8.RuneCountInString(r.ID))
		setW = max(setW, len(strings.Join(r.Settings, ", ")))
		descW = max(descW, utf8.RuneCountInString(r.Description))
	}
	pad := func(s string, n int) string { return s + strings.Repeat(" ", n-utf8.RuneCountInString(s)) }
	fmt.Fprintf(w, "  %s %s %s %s\n", pad("CHECK", idW), pad("SETTING", setW), pad("DESCRIPTION", descW), "EXPOSURE")
	for _, r := range a.Checks {
		mark, exp := " ", ""
		switch {
		case r.NA:
		case r.Badness == 0:
			mark = good
		default:
			mark, exp = bad, tenths(r.Exposure)
		}
		line := fmt.Sprintf("%s %s %s %s %8s", mark, pad(r.ID, idW), pad(strings.Join(r.Settings, ", "), setW), pad(r.Description, descW), exp)
		fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
	fmt.Fprintf(w, "\n%s Overall exposure level for %s: %s %s\n", arrow, name, tenths(a.Exposure), a.Level)
}

// tenths writes an exposure in tenths as systemd does: 98 is "9.8".
func tenths(n uint64) string { return fmt.Sprintf("%d.%d", n/10, n%10) }

// utf8Locale says the locale's character set is UTF-8, as systemd's
// is_locale_utf8 reads it from the environment; marks are ASCII
// otherwise.
func utf8Locale() bool {
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := strings.ToLower(os.Getenv(k)); v != "" {
			return strings.Contains(v, "utf-8") || strings.Contains(v, "utf8")
		}
	}
	return false
}
