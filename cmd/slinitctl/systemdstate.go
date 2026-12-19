package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/posixglob"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// unitStates are systemd's ActiveState and SubState for a service, as
// show prints them and list --state= matches them. ActiveState is
// activeWord, is-active's word, so the two agree by construction.
//
// SubState follows systemd's service states (src/core/service.c,
// state_translation_table), as far as slinit's state says them:
//
//	STARTED with a process    running   SERVICE_RUNNING: the main process is up
//	STARTED without one       exited    SERVICE_EXITED: active, nothing running
//	                                    (a scripted service whose command finished,
//	                                    an internal or triggered one, one skipped
//	                                    by a condition)
//	STARTING                  start     SERVICE_START: the start is under way
//	STOPPING                  stop      SERVICE_STOP: the stop is under way
//	STOPPED, failed           failed    SERVICE_FAILED
//	STOPPED                   dead      SERVICE_DEAD
//
// slinit does not tell apart the finer states systemd has (start-pre,
// stop-sigterm, auto-restart, reload, ...).
func unitStates(state service.ServiceState, flags uint8, failed bool) (active, sub string) {
	active = activeWord(state, failed)
	switch active {
	case "active":
		sub = "exited"
		if flags&control.StatusFlagHasPID != 0 {
			sub = "running"
		}
	case "activating":
		sub = "start"
	case "deactivating":
		sub = "stop"
	case "failed":
		sub = "failed"
	default:
		sub = "dead"
	}
	return active, sub
}

// siginfo si_code values, as systemd's ExecMainCode prints them.
const (
	cldExitedCode = 1
	cldKilledCode = 2
	cldDumpedCode = 3
)

// serviceResult is systemd's Result for a service, from its v5 status
// and is-failed's verdict: success unless it is stopped and failed, else
// timeout (it timed out), resources (its process could not be set up or
// run at all), core-dump, signal or exit-code (how the process ended),
// dependency (a service it needs failed: systemd's word for that job
// result, since its unit would stay inactive), or protocol (it failed
// without an exit status saying how: failure-conditions, or a readiness
// check). slinit does not record which of its own verdicts (watchdog,
// runtime-max-sec, managed-oom) killed a process: that run reads signal.
func serviceResult(st control.ServiceStatusInfo5, failed bool) string {
	if !failed || st.State != service.StateStopped {
		return "success"
	}
	reason := service.StoppedReason(st.StopReason)
	switch {
	case reason == service.ReasonTimedOut:
		return "timeout"
	case st.Flags&control.StatusFlagExecFailed != 0 || reason == service.ReasonExecFailed:
		return "resources"
	case reason == service.ReasonDepFailed:
		return "dependency"
	case st.SiCode == cldDumpedCode:
		return "core-dump"
	case st.SiCode == cldKilledCode:
		return "signal"
	case st.SiCode == cldExitedCode && st.SiStatus != 0:
		return "exit-code"
	}
	return "protocol"
}

// execMain is systemd's ExecMainCode and ExecMainStatus: how the main
// process last ended (si_code: 1 exited, 2 killed, 3 dumped; si_status:
// the exit status or the signal), 0 and 0 while one runs or when none
// ever ran, or it could not be started.
func execMain(st control.ServiceStatusInfo5) (code, status int32) {
	if st.Flags&(control.StatusFlagHasPID|control.StatusFlagExecFailed) != 0 ||
		service.StoppedReason(st.StopReason) == service.ReasonExecFailed {
		return 0, 0
	}
	return st.SiCode, st.SiStatus
}

// systemdShowKeys are the keys systemctl show prints that a script reads
// with -p KEY --value and that slinit's own show body (RenderShow) does
// not have: they are worked out here, from the status replies and, for
// UnitFileState, from the files on disk as is-enabled reads them.
var systemdShowKeys = []string{"ActiveState", "SubState", "LoadState", "Result",
	"MainPID", "ExecMainCode", "ExecMainStatus", "UnitFileState", "Names", "NeedDaemonReload"}

// systemdShowLines renders systemdShowKeys. pid is the v1 status's main
// PID (0 for none); unitFile is is-enabled's word, "" when it could not
// tell (the key is then left out).
func systemdShowLines(w io.Writer, id string, st control.ServiceStatusInfo5, pid int32, unitFile string) {
	failed := control.StatusShowsFailure(st)
	active, sub := unitStates(st.State, st.Flags, failed)
	code, status := execMain(st)
	if st.Flags&control.StatusFlagHasPID == 0 {
		pid = 0
	}
	fmt.Fprintf(w, "ActiveState=%s\nSubState=%s\n", active, sub)
	// A service show can print is loaded; slinit refuses to load a
	// masked one or one that does not parse, so they are never shown.
	fmt.Fprintln(w, "LoadState=loaded")
	fmt.Fprintf(w, "Result=%s\n", serviceResult(st, failed))
	fmt.Fprintf(w, "MainPID=%d\nExecMainCode=%d\nExecMainStatus=%d\n", pid, code, status)
	if unitFile != "" {
		fmt.Fprintf(w, "UnitFileState=%s\n", unitFile)
	}
	fmt.Fprintf(w, "Names=%s\n", id)
}

// needDaemonReload is systemd's NeedDaemonReload for a show body: yes when
// the service's own file is not the one it was loaded from any more, by its
// modification time, or is gone; no when it is the same, or the service has
// no file. "" when that cannot be told: a file this user may not look at, or
// a daemon that did not say when it read it.
func needDaemonReload(body string) string {
	var file, loaded string
	for _, line := range strings.Split(body, "\n") {
		if v, ok := strings.CutPrefix(line, "FragmentPath="); ok {
			file = v
		} else if v, ok := strings.CutPrefix(line, "LoadModTimestamp="); ok {
			loaded = v
		}
	}
	if file == "" {
		return "no"
	}
	at, err := time.Parse(time.RFC3339, loaded)
	if err != nil {
		return ""
	}
	fi, err := os.Stat(file)
	switch {
	case os.IsNotExist(err):
		return "yes"
	case err != nil:
		return ""
	case fi.ModTime().Unix() != at.Unix(): // the daemon's has no fraction
		return "yes"
	}
	return "no"
}

// wantsSystemdKeys says whether a show filter asks for any of
// systemdShowKeys: a show -p of slinit's own keys asks the daemon nothing
// more than it did.
func (f showFilter) wantsSystemdKeys() bool {
	return len(f.props) == 0 || slices.ContainsFunc(f.props, func(p string) bool { return slices.Contains(systemdShowKeys, p) })
}

// queryStatus5 asks for a service's v5 status.
func queryStatus5(conn net.Conn, handle uint32) (control.ServiceStatusInfo5, bool) {
	if err := control.WritePacket(conn, control.CmdServiceStatus5, control.EncodeHandle(handle)); err != nil {
		return control.ServiceStatusInfo5{}, false
	}
	rply, payload, err := readReply(conn)
	if err != nil || rply != control.RplyServiceStatus {
		return control.ServiceStatusInfo5{}, false
	}
	st, err := control.DecodeServiceStatus5(payload)
	return st, err == nil
}

// queryStatus1 asks for a service's v1 status, which alone carries the
// main PID.
func queryStatus1(conn net.Conn, handle uint32) (control.ServiceStatusInfo, bool) {
	if err := control.WritePacket(conn, control.CmdServiceStatus, control.EncodeHandle(handle)); err != nil {
		return control.ServiceStatusInfo{}, false
	}
	rply, payload, err := readReply(conn)
	if err != nil || rply != control.RplyServiceStatus {
		return control.ServiceStatusInfo{}, false
	}
	st, err := control.DecodeServiceStatus(payload)
	return st, err == nil
}

// matchesPatterns is systemctl's pattern match for the list verbs:
// fnmatch on the name, any of the patterns (none: every name). A
// systemd-style NAME.service pattern matches the service NAME.
func matchesPatterns(patterns []string, name string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, p := range patterns {
		for _, n := range []string{name, name + ".service"} {
			if posixglob.Match(p, n) {
				return true
			}
		}
	}
	return false
}

// systemdUnitTypes are systemd's unit types (unit_type_table), and
// systemdLoadStates its load states (unit_load_state_table): what -t
// accepts. Every slinit unit is a service.
var (
	systemdUnitTypes = []string{"service", "mount", "swap", "socket", "target", "device",
		"automount", "timer", "path", "slice", "scope"}
	systemdLoadStates = []string{"stub", "loaded", "not-found", "bad-setting", "error", "merged", "masked"}
)

// listFilter is what the list verbs select by, as systemctl's:
// PATTERN... operands, -t/--type and --state (--failed is
// --state=failed).
type listFilter struct {
	patterns []string
	states   []string // any of these; none: every state
	// noneOfType: -t named only types that are not service, so nothing
	// is listed.
	noneOfType bool
	failed     bool // --failed was given
	legend     bool // header and footer (list-unit-files)
	// helpTypes, helpStates: -t help or --state=help, as systemctl's,
	// asks for the words those options take rather than a list.
	helpTypes, helpStates bool
}

// listStateWords are the words list's --state selects by: the
// ActiveState and SubState show prints, and the one LoadState.
var listStateWords = []string{"active", "activating", "deactivating", "inactive", "failed",
	"running", "exited", "start", "stop", "dead", "loaded"}

// unitFileStateWords are list-unit-files' STATE column's words.
var unitFileStateWords = []string{"enabled", "disabled", "masked", "bad"}

// printListHelp prints the words -t help or --state=help asked for,
// one per line, as systemctl does; stateWords are the verb's.
func printListHelp(w io.Writer, f listFilter, stateWords []string) {
	if f.helpTypes {
		for _, t := range systemdUnitTypes {
			fmt.Fprintln(w, t)
		}
	}
	if f.helpStates {
		for _, s := range stateWords {
			fmt.Fprintln(w, s)
		}
	}
}

// active says whether the filter selects anything beyond list's default.
func (f listFilter) active() bool {
	return len(f.patterns) > 0 || len(f.states) > 0 || f.noneOfType
}

// parseListFilter takes list's and list-unit-files' filter options out of
// args: the operands are patterns. An unknown -t value is a usage error,
// as in systemctl; a --state word is not checked, as there: one that no
// service has lists nothing.
func parseListFilter(args []string) (listFilter, error) {
	f := listFilter{legend: true}
	types := []string(nil)
	addWords := func(dst *[]string, v string) {
		for _, w := range strings.Split(v, ",") {
			if w != "" {
				*dst = append(*dst, w)
			}
		}
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-t" || a == "--type" || a == "--state":
			if i+1 == len(args) {
				return f, usagef("option %s requires an argument", a)
			}
			if a == "--state" {
				addWords(&f.states, args[i+1])
			} else {
				addWords(&types, args[i+1])
			}
			i++
		case strings.HasPrefix(a, "--type="):
			addWords(&types, strings.TrimPrefix(a, "--type="))
		case strings.HasPrefix(a, "-t") && len(a) > 2:
			addWords(&types, a[2:])
		case strings.HasPrefix(a, "--state="):
			addWords(&f.states, strings.TrimPrefix(a, "--state="))
		case a == "--failed":
			f.failed = true
		case a == "--no-legend":
			f.legend = false
		case a == "--legend" && i+1 < len(args), strings.HasPrefix(a, "--legend="):
			v, ok := strings.CutPrefix(a, "--legend=")
			if !ok {
				i++
				v = args[i]
			}
			switch v {
			case "yes", "true", "1", "on", "y", "t":
				f.legend = true
			case "no", "false", "0", "off", "n", "f":
				f.legend = false
			default:
				return f, usagef("--legend: expected a boolean, got %q", v)
			}
		case a == "--legend":
			return f, usagef("--legend requires a boolean (yes or no)")
		case isOption(a):
			// The verb's other options (--json, ...) are its caller's.
		default:
			f.patterns = append(f.patterns, a)
		}
	}
	if slices.Contains(f.states, "help") {
		f.helpStates = true
	}
	if slices.Contains(types, "help") {
		f.helpTypes = true
		return f, nil
	}
	if len(types) > 0 {
		service := false
		for _, t := range types {
			switch {
			case t == "service":
				service = true
			case slices.Contains(systemdLoadStates, t):
				// systemctl still takes a load state here, for old scripts.
				f.states = append(f.states, t)
				service = true
			case !slices.Contains(systemdUnitTypes, t):
				return f, usagef("unknown unit type or load state %q (every slinit unit is a service)", t)
			}
		}
		f.noneOfType = !service
	}
	return f, nil
}

// selects says whether a loaded service is listed: its name matches a
// pattern and, with --state, one of its states is named: ActiveState,
// SubState or LoadState, as show prints them.
func (f listFilter) selects(name string, st control.ServiceStatusInfo5) bool {
	if f.noneOfType || !matchesPatterns(f.patterns, name) {
		return false
	}
	if len(f.states) == 0 {
		return true
	}
	active, sub := unitStates(st.State, st.Flags, control.StatusShowsFailure(st))
	return slices.Contains(f.states, active) || slices.Contains(f.states, sub) || slices.Contains(f.states, "loaded")
}

// cmdListFiltered is list with a filter: the lines cmdList prints, for
// the services f selects. The v5 list, which alone carries the failure
// verdict, is asked for only when --state needs it.
func cmdListFiltered(conn net.Conn, f listFilter) error {
	conn = bufferedConn{conn, bufio.NewReaderSize(conn, 64<<10)}
	entries, err := listServiceEntries(conn)
	if err != nil {
		return err
	}
	status5 := map[string]control.ServiceStatusInfo5{}
	if len(f.states) > 0 {
		v5, err := listServices5(conn)
		if err != nil {
			return err
		}
		for _, e := range v5 {
			status5[e.Name] = e.Status
		}
	}
	for _, e := range entries {
		st, have := status5[e.Name]
		if len(f.states) > 0 && !have || !f.selects(e.Name, st) {
			continue
		}
		fmt.Printf("[%s] %s%s\n", paint(stateColor(e.State), formatIndicator(e)), e.Name, formatSuffix(e))
	}
	return nil
}

// enableNowFollows: enable or disable was given --now, so its note that
// the service was not started (stopped) is left out: enableNow sees to it.
var enableNowFollows bool

// enableOpts are the global options enable and disable pass on.
type enableOpts struct {
	from                string
	dinitCompat, noWait bool
}

// enableDisableEach is enable and disable for every name, in
// systemctl's order: enable resolves every name before it enables any
// (a name that cannot be loaded enables nothing), then enables each;
// with --now, the services enabled are started once all of them are.
// disable goes on past a name it cannot disable, as systemctl's does,
// and with --now stops the ones it disabled once all are. With one name
// each is what it always was.
func enableDisableEach(conn net.Conn, enable bool, names []string, now bool, o enableOpts) error {
	if enable && !peerIsDinit {
		if err := checkEachServiceArg(names, func(name string) error {
			_, err := loadServiceHandle(conn, name)
			return err
		}); err != nil {
			return err
		}
	}
	var done []string
	err := eachServiceArg(names, func(name string) error {
		var err error
		if enable {
			err = cmdEnable(conn, name, o.from, o.noWait)
		} else {
			err = cmdDisable(conn, name, o.from, o.dinitCompat, o.noWait)
		}
		if err == nil {
			done = append(done, name)
		}
		return err
	})
	if !now || len(done) == 0 {
		return err
	}
	if nowErr := eachServiceArg(done, func(name string) error {
		return enableNow(conn, name, enable, o.noWait)
	}); nowErr != nil {
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinitctl: Error: %v\n", err)
		}
		err = nowErr
	}
	return err
}

// enableNow is enable --now's and disable --now's second half, as
// systemctl's: start a service enable left stopped (it was enabled
// already, or the service it is enabled from is not running), stop one
// disable left running (it was started explicitly, or something else
// requires it). A service already where --now wants it is left alone,
// so --now adds nothing to an enable that started it.
func enableNow(conn net.Conn, name string, start, noWait bool) error {
	st, err := getServiceStatus(conn, name)
	if err != nil {
		return err
	}
	if start {
		if st.State == service.StateStarted || st.State == service.StateStarting {
			return nil
		}
		return cmdStart(conn, name, false, noWait)
	}
	if st.State == service.StateStopped {
		return nil
	}
	return cmdStop(conn, name, false, false, false, noWait)
}

// runServiceType maps systemd-run's --service-type (Type=) onto run's
// --type: simple and exec are a process service (exec's wait for the
// execve is what a process service's start already is), oneshot is a
// scripted one. The rest have no transient form here: forking needs a
// pid-file run does not write (bgprocess), notify and notify-reload a
// readiness protocol, dbus a bus name, idle a job queue.
func runServiceType(t string) (string, error) {
	switch t {
	case "simple", "exec":
		return "process", nil
	case "oneshot":
		return "scripted", nil
	case "forking":
		return "", usagef("run: --service-type=forking is not supported: a bgprocess service needs a pid-file, which run does not set up")
	case "notify", "notify-reload", "dbus", "idle":
		return "", usagef("run: --service-type=%s is not supported: run starts simple, exec and oneshot services", t)
	}
	return "", usagef("run: unknown --service-type %q (simple, exec, oneshot)", t)
}
