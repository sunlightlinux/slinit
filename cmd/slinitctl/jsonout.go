package main

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// jsonOpts are --json and -j, spelled as slinit-loginctl and
// slinit-hostnamectl spell them (and systemd's tools): --json=MODE with
// MODE pretty, short or off, and -j for pretty on a terminal, short
// otherwise.
var jsonOpts = []cmdOpt{
	{names: "--json", arg: "MODE", help: "Print JSON: pretty, short or off"},
	{names: "-j", help: "--json=pretty on a terminal, short otherwise"},
}

// parseJSONFlag takes --json/-j out of args: mode is "", "pretty" or
// "short".
func parseJSONFlag(args []string) (mode string, rest []string, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		v, ok := strings.CutPrefix(a, "--json=")
		switch {
		case a == "--json":
			if i+1 >= len(args) {
				return "", nil, usagef("--json requires an argument (pretty, short or off)")
			}
			i++
			v, ok = args[i], true
		case a == "-j":
			mode = "short"
			if _, err := unix.IoctlGetTermios(int(os.Stdout.Fd()), unix.TCGETS); err == nil {
				mode = "pretty"
			}
			continue
		}
		if !ok {
			rest = append(rest, a)
			continue
		}
		switch v {
		case "pretty", "short":
			mode = v
		case "off":
			mode = ""
		default:
			return "", nil, usagef("--json must be pretty, short or off, not %q", v)
		}
	}
	return mode, rest, nil
}

// stripJSONFlag is args without --json/-j, as parseJSONFlag takes them
// out, for deciding which socket a command goes to before it is parsed.
func stripJSONFlag(args []string) ([]string, error) {
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--json":
			if i+1 >= len(args) {
				return nil, usagef("--json requires an argument (pretty, short or off)")
			}
			i++
		case a == "-j", strings.HasPrefix(a, "--json="):
		default:
			rest = append(rest, a)
		}
	}
	return rest, nil
}

// writeJSON writes v as one JSON document.
func writeJSON(w io.Writer, mode string, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if mode == "pretty" {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

// listEntry is a service as list --json gives it: what list prints,
// from the same list reply, and is-active's word for its state.
type listEntry struct {
	Name         string `json:"name"`
	State        string `json:"state"`
	SlinitState  string `json:"slinit_state"`
	Target       string `json:"target"`
	Type         string `json:"type"`
	PID          int    `json:"pid,omitempty"`
	MarkedActive bool   `json:"marked_active"`
	HasConsole   bool   `json:"has_console"`
	StopReason   string `json:"stop_reason,omitempty"`
}

// cmdListJSON is list --json (failedOnly: list --failed --json): an
// array, empty when nothing is loaded or failed; f selects as list's
// PATTERN..., -t and --state do.
func cmdListJSON(w io.Writer, conn net.Conn, mode string, failedOnly bool, f listFilter) error {
	entries, err := listServiceEntries(conn)
	if err != nil {
		return err
	}
	// The failure verdict and stop reason ride the v5 list only.
	v5, err := listServices5(conn)
	if err != nil {
		return err
	}
	status5 := map[string]control.ServiceStatusInfo5{}
	for _, e := range v5 {
		status5[e.Name] = e.Status
	}
	out := []listEntry{}
	for _, e := range entries {
		st, have := status5[e.Name]
		failed := have && control.StatusShowsFailure(st)
		if failedOnly && !failed || len(f.states) > 0 && !have || !f.selects(e.Name, st) {
			continue
		}
		le := listEntry{
			Name:         e.Name,
			State:        activeWord(e.State, failed),
			SlinitState:  strings.ToLower(formatState(e.State)),
			Target:       formatTarget(e.TargetState),
			Type:         e.SvcType.String(),
			MarkedActive: e.Flags&control.StatusFlagMarkedActive != 0,
			HasConsole:   e.Flags&control.StatusFlagHasConsole != 0,
		}
		if e.PID > 0 {
			le.PID = int(e.PID)
		}
		if have && slices.Contains([]string{"inactive", "failed"}, le.State) {
			if r := stopReasonStr(st.StopReason); r != "normal" {
				le.StopReason = r
			}
		}
		out = append(out, le)
	}
	return writeJSON(w, mode, out)
}

// cmdStatusJSON is status --json: an array with one object per service
// named, from what the text is printed from (gatherStatus). The
// services found are printed even when one is not; the first error is
// returned.
func cmdStatusJSON(w io.Writer, conn net.Conn, names []string, mode string, long, readOnly bool) error {
	switch {
	case len(names) == 0:
		return usagef("status --json: name the services (the overview has no JSON form)")
	case long:
		return usagef("status --json: -l has no JSON form; show prints every field")
	}
	gather := gatherStatus
	if readOnly {
		// The read-only socket's status has no type; its list does.
		entries, err := listServiceEntries(conn)
		if err != nil {
			return err
		}
		types := map[string]service.ServiceType{}
		for _, e := range entries {
			types[e.Name] = e.SvcType
		}
		gather = func(conn net.Conn, name string) (statusView, error) {
			return gatherStatusReadOnly(conn, name, types)
		}
	}
	out := []statusView{}
	var first error
	for _, n := range names {
		v, err := gather(conn, n)
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		out = append(out, v)
	}
	if err := writeJSON(w, mode, out); err != nil {
		return err
	}
	return first
}
