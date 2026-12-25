package main

import (
	"fmt"
	"io"
	"math"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/service"
)

const (
	// restartPlanMax is how many restarts are gone through.
	restartPlanMax = 100000
	// restartRowsCycle is how many are shown of delays that never settle.
	restartRowsCycle = 20
)

// noDelayNote is for a bgprocess service without smooth-recovery, whose
// automatic restart does not look at restart-delay.
const noDelayNote = "no restart delay is kept: a bgprocess service without smooth-recovery " +
	"is restarted as soon as it has stopped, a second after its daemon began at the earliest"

// restartRow is one restart of analyze restart-delays --json.
type restartRow struct {
	Restart int   `json:"restart"`
	Delay   int64 `json:"delayUSec"`
	Total   int64 `json:"totalUSec"`
}

// restartView is a service as analyze restart-delays --json gives it.
type restartView struct {
	Name     string       `json:"name"`
	Path     string       `json:"path,omitempty"`
	Restarts []restartRow `json:"restarts"`
	// Further is the delay of every restart after those.
	Further *int64 `json:"furtherDelayUSec,omitempty"`
	Random  int64  `json:"randomizedDelayUSec,omitempty"`
	// The restart that is refused, by which setting, and when.
	Limit        string `json:"limit,omitempty"`
	LimitRestart int    `json:"limitRestart,omitempty"`
	LimitAt      *int64 `json:"limitUSec,omitempty"`
	// Note says why there are no delays for a service that is restarted.
	Note string `json:"note,omitempty"`

	startOver bool // a delay is shorter than the one before it
}

// cmdAnalyzeRestartDelays is systemd-analyze restart-delays for the
// descriptions on disk: how long each automatic restart of a service that
// fails at once waits, and which restart a limit refuses.
func cmdAnalyzeRestartDelays(w, errw io.Writer, args []string, dl *config.DirLoader) int {
	mode, names, err := parseJSONFlag(args)
	if err == nil {
		for _, n := range names {
			if strings.HasPrefix(n, "-") {
				err = fmt.Errorf("unknown option %s", n)
			}
		}
	}
	if err == nil && len(names) == 0 {
		err = fmt.Errorf("name a service")
	}
	if err != nil {
		fmt.Fprintf(errw, "slinitctl: analyze restart-delays: %v\n", err)
		return exitUsage
	}
	rc := 0
	views := []restartView{}
	for i, n := range names {
		desc, path, err := dl.Description(n)
		if err == nil && desc.Type != service.TypeProcess && desc.Type != service.TypeBGProcess {
			err = fmt.Errorf("type = %s has no restart delay", desc.Type)
		}
		if err != nil {
			fmt.Fprintf(errw, "slinitctl: analyze restart-delays %s: %v\n", n, err)
			rc = 1
			continue
		}
		v := restartView{Name: n, Path: path, Restarts: []restartRow{}, Random: desc.RestartRandomizedDelay.Microseconds()}
		var plan service.RestartPlan
		switch {
		case desc.AutoRestart == service.RestartNever:
		case desc.Type == service.TypeBGProcess && !desc.SmoothRecovery:
			v.Note, v.Random = noDelayNote, 0
		default:
			plan = desc.PlanRestarts(restartPlanMax)
		}
		settled := fillRestartView(&v, plan)
		if mode != "" {
			views = append(views, v)
			continue
		}
		if i > 0 {
			fmt.Fprintln(w)
		}
		if len(names) > 1 {
			fmt.Fprintf(w, "%s:\n", n)
		}
		if desc.AutoRestart == service.RestartNever {
			fmt.Fprintf(w, "%s has restart = no: it is never restarted.\n", n)
			continue
		}
		if v.Note != "" {
			fmt.Fprintf(w, "%s: %s.\n", n, v.Note)
			continue
		}
		printRestartView(w, v, settled)
	}
	if mode != "" {
		if err := writeJSON(w, mode, views); err != nil {
			fmt.Fprintf(errw, "slinitctl: analyze restart-delays: %v\n", err)
			return 1
		}
	}
	return rc
}

// fillRestartView puts the restarts up to where the delay stops changing
// into v, with what comes after. false: the delays never settle, as when a
// new restart-limit-interval starts a linear backoff over.
func fillRestartView(v *restartView, plan service.RestartPlan) bool {
	n := len(plan.Delays)
	rows := n
	for rows > 1 && plan.Delays[rows-1] == plan.Delays[rows-2] {
		rows--
	}
	settled := plan.Limit != "" || rows <= n/2
	if !settled {
		rows = restartRowsCycle
	}
	var total time.Duration
	for i, d := range plan.Delays {
		if total += d; total < 0 { // restart-delay = infinity
			total = math.MaxInt64
		}
		v.startOver = v.startOver || i > 0 && d < plan.Delays[i-1]
		if i < rows {
			v.Restarts = append(v.Restarts, restartRow{i + 1, d.Microseconds(), total.Microseconds()})
		}
	}
	if n > rows && settled {
		further := plan.Delays[n-1].Microseconds()
		v.Further = &further
	}
	if plan.Limit != "" {
		at := total.Microseconds()
		v.Limit, v.LimitRestart, v.LimitAt = plan.Limit, n+1, &at
	}
	return settled
}

func printRestartView(w io.Writer, v restartView, settled bool) {
	us := func(n int64) string {
		if n >= math.MaxInt64/2/1000 { // the setting's infinity, or a sum with it
			return "infinity"
		}
		return (time.Duration(n) * time.Microsecond).Round(time.Millisecond).String()
	}
	if len(v.Restarts) > 0 {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
		fmt.Fprintln(tw, "RESTART\tDELAY\tTOTAL\t")
		for _, r := range v.Restarts {
			fmt.Fprintf(tw, "%d\t%s\t%s\t\n", r.Restart, us(r.Delay), us(r.Total))
		}
		tw.Flush()
		fmt.Fprintln(w)
	}
	if v.Further != nil {
		fmt.Fprintf(w, "Every further restart waits %s.\n", us(*v.Further))
	}
	if !settled {
		if v.startOver {
			fmt.Fprintln(w, "The delays go on changing: they start over with each new restart-limit-interval.")
		} else {
			fmt.Fprintf(w, "The delays go on growing after these, for %d restarts at least.\n", restartPlanMax)
		}
	}
	if v.Random > 0 {
		fmt.Fprintf(w, "Each delay is up to %s longer, at random (restart-randomized-delay).\n", us(v.Random))
	}
	switch {
	case v.Limit != "":
		fmt.Fprintf(w, "Restart %d is refused by %s, %s after the first start.\n", v.LimitRestart, v.Limit, us(*v.LimitAt))
	default:
		fmt.Fprintf(w, "No limit ends the restarts (%d looked at).\n", restartPlanMax)
	}
}
