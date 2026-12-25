package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// timerRow is one line of list-timers: a loaded service with
// start-on-calendar.
type timerRow struct {
	name, expr string
	next, last time.Time
	persistent bool
	delay      string
}

// cmdListTimers is systemctl list-timers for start-on-calendar: every
// loaded service with one, by the time it next runs. The next time is
// reckoned here from the expression (a randomized delay comes on top);
// the last start is known for a persistent one, whose record slinit
// keeps. With patterns, only the services whose name matches one.
func cmdListTimers(conn net.Conn, patterns []string, now time.Time, user bool) error {
	if user {
		// A user daemon keeps its records under the user's state
		// directory, not the system's.
		if d := service.UserCronPersistDir(); d != "" {
			service.SetCronPersistDir(d)
		}
	}
	// One buffered reader for the whole exchange: the list reply is a
	// packet per service, and the shows follow on the same stream.
	conn = bufferedConn{conn, bufio.NewReaderSize(conn, 64<<10)}
	if err := control.WritePacket(conn, control.CmdListServices, nil); err != nil {
		return err
	}
	var names []string
	for {
		rply, payload, err := readReply(conn)
		if err != nil {
			return err
		}
		if rply == control.RplyListDone {
			break
		}
		if rply != control.RplySvcInfo {
			return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
		}
		entry, _, err := control.DecodeSvcInfo(payload)
		if err != nil {
			return err
		}
		if matchesPatterns(patterns, entry.Name) {
			names = append(names, entry.Name)
		}
	}
	var rows []timerRow
	for _, name := range names {
		body, err := showBody(conn, name)
		if errors.Is(err, errNotLoaded) {
			continue // unloaded meanwhile
		}
		if err != nil {
			return err
		}
		if r, ok := timerRowFrom(name, body, now, service.KernelBootTime()); ok {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 && len(patterns) > 0 {
		fmt.Fprintf(&stdout, "No loaded service matching %s has a timer.\n", strings.Join(patterns, " "))
		return nil
	}
	printTimers(&stdout, rows, now)
	return nil
}

var errNotLoaded = errors.New("not loaded")

// showBody shows a loaded service. It finds the service rather than
// loads it: a listing must not load from disk one another client
// unloaded since.
func showBody(conn net.Conn, name string) (string, error) {
	if err := control.WritePacket(conn, control.CmdFindService, control.EncodeServiceName(name)); err != nil {
		return "", err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return "", err
	}
	if rply == control.RplyNoService {
		return "", errNotLoaded
	}
	if rply != control.RplyServiceRecord || len(payload) < 5 {
		return "", fmt.Errorf("find %s: unexpected reply %s", name, control.ReplyWord(rply))
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])
	if err := control.WritePacket(conn, control.CmdServiceShow, control.EncodeHandle(handle)); err != nil {
		return "", err
	}
	rply, payload, err = readReply(conn)
	if err != nil {
		return "", err
	}
	if rply != control.RplyServiceShow {
		return "", fmt.Errorf("show: unexpected reply %s", control.ReplyWord(rply))
	}
	return string(payload), nil
}

// timerRowFrom reads a show body; ok is false for a service with no
// start-on-calendar.
func timerRowFrom(name, body string, now, boot time.Time) (timerRow, bool) {
	r := timerRow{name: name}
	var bootSec, activeSec, onActiveSec, inactiveSec, offset, fixed time.Duration
	var onClock, onZone bool
	var started, stopped, monoNext, monoLast, pending time.Time
	var state, typ string
	var exprs []string
	for _, line := range strings.Split(body, "\n") {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "OnCalendar":
			exprs = append(exprs, v) // one line per expression
		case "OnCalendarPersistent":
			r.persistent = v == "yes"
		case "OnCalendarPendingTimestamp":
			pending, _ = time.Parse(time.RFC3339, v)
		case "OnCalendarRandomizedDelay":
			r.delay = v
		case "OnCalendarFixedDelay":
			// The delay itself, the same every time: in the time shown.
			fixed, _ = time.ParseDuration(v)
		case "OnCalendarOffset":
			offset, _ = time.ParseDuration(v)
		case "OnClockChange":
			onClock = v == "yes"
		case "OnTimezoneChange":
			onZone = v == "yes"
		case "OnBootSec":
			bootSec, _ = time.ParseDuration(v)
		case "OnUnitActiveSec":
			activeSec, _ = time.ParseDuration(v)
		case "OnActiveSec":
			onActiveSec, _ = time.ParseDuration(v)
		case "OnUnitInactiveSec":
			inactiveSec, _ = time.ParseDuration(v)
		case "State":
			state = v
		case "Type":
			typ = v
		case "ActiveEnterTimestamp":
			started, _ = time.Parse(time.RFC3339, v)
		case "InactiveEnterTimestamp":
			stopped, _ = time.Parse(time.RFC3339, v)
		case "MonotonicNextElapseTimestamp":
			monoNext, _ = time.Parse(time.RFC3339, v)
		case "MonotonicLastTriggerTimestamp":
			monoLast, _ = time.Parse(time.RFC3339, v)
		}
	}
	r.expr = strings.Join(exprs, "; ")
	if r.expr == "" && bootSec == 0 && activeSec == 0 && onActiveSec == 0 && inactiveSec == 0 && !onClock && !onZone {
		return r, false
	}
	if fixed > 0 {
		r.delay = "" // in the times below
	}
	var what []string
	if r.expr != "" {
		what = append(what, r.expr)
		if offset > 0 {
			what[0] += " + " + offset.String()
		}
		if spec, err := service.ParseCalendars(exprs[0], exprs[1:]...); err == nil {
			// The first time named, moved by the offset, whose start
			// (after the fixed delay) is still ahead.
			if n := spec.NextAfter(now.Add(-fixed - offset)); !n.IsZero() {
				r.next = n.Add(offset + fixed)
			}
		}
		if !pending.IsZero() {
			// The last time named has gone by and its start, delayed,
			// is still to come; the calendar is reckoned on from it.
			r.next, r.delay = pending, ""
		}
	}
	// The monotonic times, as the starter reckons them: the boot one if
	// still ahead, the interval after the last start (the starter also
	// counts its own last start, which show does not have).
	//
	// A daemon that says when the timer it armed elapses
	// (MonotonicNextElapseTimestamp) is believed instead:
	// it alone knows when start-on-active-sec was armed and what the
	// timers last started, and its time has the delay in.
	earliest := func(t time.Time) {
		if !monoNext.IsZero() {
			return
		}
		t = t.Add(fixed)
		if t.After(now) && (r.next.IsZero() || t.Before(r.next)) {
			r.next = t
		}
	}
	if !monoNext.IsZero() && (r.next.IsZero() || monoNext.Before(r.next)) {
		// Shown also when it is due this second: the start is under way.
		r.next = monoNext
		r.delay = ""
	}
	if bootSec > 0 {
		what = append(what, "boot+"+bootSec.String())
		earliest(boot.Add(bootSec))
	}
	if activeSec > 0 {
		what = append(what, "every "+activeSec.String()+" after start")
		if !started.IsZero() {
			earliest(started.Add(activeSec))
		}
	}
	if onActiveSec > 0 {
		what = append(what, "once, "+onActiveSec.String()+" after it was armed")
	}
	if inactiveSec > 0 {
		what = append(what, "every "+inactiveSec.String()+" after stop")
		// A stopped service counts from its stop. A scripted job that has
		// finished stays STARTED and counts from the later of that and
		// its stop, as the starter does; any other service that is up has
		// nothing armed, and its last stop is not the one that counts.
		base := time.Time{}
		switch {
		case state == "STOPPED":
			base = stopped
		case state == "STARTED" && typ == "scripted":
			base = started
			if stopped.After(base) {
				base = stopped
			}
		}
		if !base.IsZero() {
			earliest(base.Add(inactiveSec))
		}
	}
	if onClock {
		what = append(what, "on clock change")
	}
	if onZone {
		what = append(what, "on time zone change")
	}
	r.expr = strings.Join(what, "; ")
	if r.persistent {
		r.last, _ = service.ReadCalendarStamp(name)
	}
	if monoLast.After(r.last) {
		r.last = monoLast
	}
	return r, true
}

func printTimers(w io.Writer, rows []timerRow, now time.Time) {
	if len(rows) == 0 {
		fmt.Fprintln(w, "No loaded service has a timer (start-on-calendar, start-on-boot-sec, start-on-unit-active-sec, "+
			"start-on-active-sec, start-on-unit-inactive-sec, start-on-clock-change, start-on-timezone-change).")
		return
	}
	// By next run; one with none (an expression past its last match) last.
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].next, rows[j].next
		if a.IsZero() != b.IsZero() {
			return b.IsZero()
		}
		return a.Before(b)
	})
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NEXT\tLEFT\tLAST\tSERVICE\tCALENDAR")
	for _, r := range rows {
		next, left := "-", "-"
		if !r.next.IsZero() {
			next = r.next.Format("Mon 2006-01-02 15:04:05")
			left = roughDuration(r.next.Sub(now))
			if r.delay != "" {
				left += " (+ up to " + r.delay + ")"
			}
		}
		last := "-"
		if !r.last.IsZero() {
			last = r.last.Local().Format("Mon 2006-01-02 15:04:05")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", next, left, last, r.name, r.expr)
	}
	tw.Flush()
}

// roughDuration is a duration to the minute, as list-timers shows it:
// "2d 3h", "5h 12min", "40s".
func roughDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	days := int(d / (24 * time.Hour))
	h := int(d/time.Hour) % 24
	m := int(d/time.Minute) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, h)
	case h > 0:
		return fmt.Sprintf("%dh %dmin", h, m)
	}
	return fmt.Sprintf("%dmin", m)
}
