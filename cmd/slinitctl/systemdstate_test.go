package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// showKeys parses systemdShowLines' output.
func showKeys(t *testing.T, st control.ServiceStatusInfo5, pid int32, unitFile string) map[string]string {
	t.Helper()
	var b bytes.Buffer
	systemdShowLines(&b, "web", st, pid, unitFile)
	kv := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("line %q is not Key=Value", line)
		}
		if _, dup := kv[k]; dup {
			t.Fatalf("%s printed twice", k)
		}
		kv[k] = v
	}
	return kv
}

// show's ActiveState is is-active's word for every slinit state, stop
// reason, status flag and exit status there is, and its SubState and
// Result say nothing the ActiveState contradicts. They are computed
// from the same reply; is-active reaches the failure verdict another
// way (only for a stopped service), which is what this holds together.
func TestShowStatesAgreeWithIsActive(t *testing.T) {
	states := []service.ServiceState{service.StateStopped, service.StateStarting, service.StateStarted, service.StateStopping}
	reasons := []service.StoppedReason{service.ReasonNormal, service.ReasonDepRestart, service.ReasonDepFailed,
		service.ReasonFailed, service.ReasonExecFailed, service.ReasonTimedOut, service.ReasonTerminated}
	flagSets := []uint8{0, control.StatusFlagHasPID, control.StatusFlagStartFailed, control.StatusFlagExecFailed,
		control.StatusFlagFailedFlip, control.StatusFlagStartFailed | control.StatusFlagFailedFlip,
		control.StatusFlagHasPID | control.StatusFlagMarkedActive}
	exits := [][2]int32{{0, 0}, {cldExitedCode, 0}, {cldExitedCode, 3}, {cldKilledCode, 9}, {cldKilledCode, 15}, {cldDumpedCode, 11}}
	subStates := map[string][]string{ // the SubStates each ActiveState allows
		"active": {"running", "exited"}, "activating": {"start"}, "deactivating": {"stop"},
		"failed": {"failed"}, "inactive": {"dead"},
	}
	n := 0
	for _, state := range states {
		for _, reason := range reasons {
			for _, flags := range flagSets {
				for _, ex := range exits {
					n++
					st := control.ServiceStatusInfo5{State: state, Flags: flags, StopReason: uint8(reason), SiCode: ex[0], SiStatus: ex[1]}
					kv := showKeys(t, st, 42, "")
					isActive := isActiveWord(state, func() bool { return control.StatusShowsFailure(st) })
					where := func() string {
						return fmt.Sprintf("%s %s flags %#x si %d/%d", state, reason, flags, ex[0], ex[1])
					}
					if kv["ActiveState"] != isActive {
						t.Errorf("%s: show ActiveState=%s, is-active %s", where(), kv["ActiveState"], isActive)
					}
					if !slices.Contains(subStates[kv["ActiveState"]], kv["SubState"]) {
						t.Errorf("%s: SubState=%s under ActiveState=%s", where(), kv["SubState"], kv["ActiveState"])
					}
					if (kv["Result"] != "success") != (kv["ActiveState"] == "failed") {
						t.Errorf("%s: Result=%s under ActiveState=%s", where(), kv["Result"], kv["ActiveState"])
					}
					if (kv["MainPID"] != "0") != (flags&control.StatusFlagHasPID != 0) {
						t.Errorf("%s: MainPID=%s with flags %#x", where(), kv["MainPID"], flags)
					}
					if kv["LoadState"] != "loaded" || kv["Names"] != "web" {
						t.Errorf("%s: LoadState=%s Names=%s", where(), kv["LoadState"], kv["Names"])
					}
				}
			}
		}
	}
	if n != 4*7*7*6 {
		t.Fatalf("enumerated %d cases", n)
	}
}

// The SubState and Result rows, each against systemd's meaning.
func TestShowSystemdValues(t *testing.T) {
	for _, c := range []struct {
		name                          string
		st                            control.ServiceStatusInfo5
		active, sub, result, code, ex string
	}{
		{"running process", control.ServiceStatusInfo5{State: service.StateStarted, Flags: control.StatusFlagHasPID}, "active", "running", "success", "0", "0"},
		{"finished scripted", control.ServiceStatusInfo5{State: service.StateStarted, SiCode: cldExitedCode}, "active", "exited", "success", "1", "0"},
		{"starting", control.ServiceStatusInfo5{State: service.StateStarting, Flags: control.StatusFlagHasPID}, "activating", "start", "success", "0", "0"},
		{"stopping", control.ServiceStatusInfo5{State: service.StateStopping, Flags: control.StatusFlagHasPID}, "deactivating", "stop", "success", "0", "0"},
		{"stopped on request", control.ServiceStatusInfo5{State: service.StateStopped, SiCode: cldKilledCode, SiStatus: 15}, "inactive", "dead", "success", "2", "15"},
		{"exit 3", control.ServiceStatusInfo5{State: service.StateStopped, StopReason: uint8(service.ReasonTerminated), SiCode: cldExitedCode, SiStatus: 3}, "failed", "failed", "exit-code", "1", "3"},
		{"SIGKILL", control.ServiceStatusInfo5{State: service.StateStopped, StopReason: uint8(service.ReasonTerminated), SiCode: cldKilledCode, SiStatus: 9}, "failed", "failed", "signal", "2", "9"},
		{"core", control.ServiceStatusInfo5{State: service.StateStopped, StopReason: uint8(service.ReasonTerminated), SiCode: cldDumpedCode, SiStatus: 11}, "failed", "failed", "core-dump", "3", "11"},
		{"start timeout", control.ServiceStatusInfo5{State: service.StateStopped, StopReason: uint8(service.ReasonTimedOut), Flags: control.StatusFlagStartFailed, SiCode: cldKilledCode, SiStatus: 15}, "failed", "failed", "timeout", "2", "15"},
		// The wire's si_code holds the errno then: not an exit.
		{"exec failed", control.ServiceStatusInfo5{State: service.StateStopped, StopReason: uint8(service.ReasonExecFailed), Flags: control.StatusFlagStartFailed | control.StatusFlagExecFailed, SiCode: 2}, "failed", "failed", "resources", "0", "0"},
		{"dependency", control.ServiceStatusInfo5{State: service.StateStopped, StopReason: uint8(service.ReasonDepFailed)}, "failed", "failed", "dependency", "0", "0"},
		// failure-conditions = process-stops: a clean exit counts.
		{"clean exit, failed", control.ServiceStatusInfo5{State: service.StateStopped, StopReason: uint8(service.ReasonTerminated), Flags: control.StatusFlagFailedFlip, SiCode: cldExitedCode}, "failed", "failed", "protocol", "1", "0"},
		// failure-conditions = none: a failing exit does not.
		{"exit 1, not failed", control.ServiceStatusInfo5{State: service.StateStopped, StopReason: uint8(service.ReasonTerminated), Flags: control.StatusFlagFailedFlip, SiCode: cldExitedCode, SiStatus: 1}, "inactive", "dead", "success", "1", "1"},
	} {
		kv := showKeys(t, c.st, 7, "enabled")
		got := []string{kv["ActiveState"], kv["SubState"], kv["Result"], kv["ExecMainCode"], kv["ExecMainStatus"]}
		want := []string{c.active, c.sub, c.result, c.code, c.ex}
		if !slices.Equal(got, want) {
			t.Errorf("%s: ActiveState, SubState, Result, ExecMainCode, ExecMainStatus = %q, want %q", c.name, got, want)
		}
		if kv["UnitFileState"] != "enabled" {
			t.Errorf("%s: UnitFileState=%q", c.name, kv["UnitFileState"])
		}
	}
	// is-enabled had no answer: the key is left out, not printed empty.
	if _, ok := showKeys(t, control.ServiceStatusInfo5{}, 0, "")["UnitFileState"]; ok {
		t.Error("UnitFileState printed with no verdict")
	}
}

// NeedDaemonReload compares the file with what the daemon loaded.
func TestNeedDaemonReload(t *testing.T) {
	file := filepath.Join(t.TempDir(), "web")
	if err := os.WriteFile(file, []byte("type = internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 600, time.UTC)
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
	stamp := func(at time.Time) string { return "LoadModTimestamp=" + at.Format(time.RFC3339) + "\n" }
	for _, c := range []struct{ name, body, want string }{
		{"as loaded", "Id=web\nFragmentPath=" + file + "\n" + stamp(at), "no"},
		{"as loaded, another time zone", "FragmentPath=" + file + "\n" + stamp(at.In(time.FixedZone("", 7200))), "no"},
		{"changed", "FragmentPath=" + file + "\n" + stamp(at.Add(-time.Minute)), "yes"},
		{"put back to an older one", "FragmentPath=" + file + "\n" + stamp(at.Add(time.Minute)), "yes"},
		{"gone", "FragmentPath=" + file + ".gone\n" + stamp(at), "yes"},
		{"no file", "Id=web\n", "no"},
		{"no stamp", "FragmentPath=" + file + "\n", ""},
	} {
		if got := needDaemonReload(c.body); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// show -p of slinit's own keys asks nothing more of the daemon.
func TestShowFilterWantsSystemdKeys(t *testing.T) {
	for _, c := range []struct {
		props []string
		want  bool
	}{
		{nil, true},
		{[]string{"State"}, false},
		{[]string{"State", "ActiveState"}, true},
		{[]string{"UnitFileState"}, true},
		{[]string{"NRestarts"}, false}, // the daemon's body has it
	} {
		if got := (showFilter{props: c.props}).wantsSystemdKeys(); got != c.want {
			t.Errorf("%q: %v, want %v", c.props, got, c.want)
		}
	}
}

func TestParseListFilter(t *testing.T) {
	for _, c := range []struct {
		args     []string
		patterns []string
		states   []string
		none     bool
		legend   bool
		bad      bool
	}{
		{nil, nil, nil, false, true, false},
		{[]string{"web*", "db"}, []string{"web*", "db"}, nil, false, true, false},
		{[]string{"-t", "service", "web*"}, []string{"web*"}, nil, false, true, false},
		{[]string{"-tservice"}, nil, nil, false, true, false},
		{[]string{"--type=service,socket"}, nil, nil, false, true, false},
		{[]string{"--type", "socket,timer"}, nil, nil, true, true, false},
		{[]string{"-t", "masked"}, nil, []string{"masked"}, false, true, false}, // a load state, as systemctl
		{[]string{"--type=bogus"}, nil, nil, false, true, true},
		{[]string{"--state=failed,running", "--state", "exited"}, nil, []string{"failed", "running", "exited"}, false, true, false},
		{[]string{"--state=nosuchword"}, nil, []string{"nosuchword"}, false, true, false}, // not checked, as systemctl
		{[]string{"--no-legend"}, nil, nil, false, false, false},
		{[]string{"--legend=no"}, nil, nil, false, false, false},
		{[]string{"--legend", "false", "--legend=yes"}, nil, nil, false, true, false},
		{[]string{"--legend=maybe"}, nil, nil, false, true, true},
		{[]string{"--legend"}, nil, nil, false, true, true},
		{[]string{"--failed", "-j", "c*"}, []string{"c*"}, nil, false, true, false},
	} {
		f, err := parseListFilter(c.args)
		if c.bad {
			if !errors.As(err, new(usageError)) {
				t.Errorf("%q: %v, want a usage error", c.args, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", c.args, err)
			continue
		}
		if !slices.Equal(f.patterns, c.patterns) || !slices.Equal(f.states, c.states) || f.noneOfType != c.none || f.legend != c.legend {
			t.Errorf("%q: patterns %q states %q none %v legend %v; want %q %q %v %v",
				c.args, f.patterns, f.states, f.noneOfType, f.legend, c.patterns, c.states, c.none, c.legend)
		}
	}
}

func TestListFilterSelects(t *testing.T) {
	running := control.ServiceStatusInfo5{State: service.StateStarted, Flags: control.StatusFlagHasPID}
	failed := control.ServiceStatusInfo5{State: service.StateStopped, StopReason: uint8(service.ReasonTerminated), SiCode: cldExitedCode, SiStatus: 1}
	stopped := control.ServiceStatusInfo5{State: service.StateStopped}
	for _, c := range []struct {
		f    listFilter
		name string
		st   control.ServiceStatusInfo5
		want bool
	}{
		{listFilter{}, "web", running, true},
		{listFilter{patterns: []string{"w*"}}, "web", running, true},
		{listFilter{patterns: []string{"db", "w?b"}}, "web", running, true},
		{listFilter{patterns: []string{"web.service"}}, "web", running, true},
		{listFilter{patterns: []string{"*.service"}}, "web", running, true},
		{listFilter{patterns: []string{"db"}}, "web", running, false},
		{listFilter{noneOfType: true}, "web", running, false},
		{listFilter{states: []string{"active"}}, "web", running, true},
		{listFilter{states: []string{"running"}}, "web", running, true},
		{listFilter{states: []string{"exited"}}, "web", running, false},
		{listFilter{states: []string{"failed"}}, "web", failed, true},
		{listFilter{states: []string{"failed"}}, "web", stopped, false},
		{listFilter{states: []string{"inactive", "dead"}}, "web", stopped, true},
		{listFilter{states: []string{"loaded"}}, "web", stopped, true},
		{listFilter{states: []string{"nosuchword"}}, "web", stopped, false},
		{listFilter{patterns: []string{"db"}, states: []string{"active"}}, "web", running, false},
	} {
		if got := c.f.selects(c.name, c.st); got != c.want {
			t.Errorf("%+v selects %s: %v, want %v", c.f, c.name, got, c.want)
		}
	}
}

func TestRunServiceType(t *testing.T) {
	for in, want := range map[string]string{
		"simple": "process", "exec": "process", "oneshot": "scripted",
		"forking": "", "notify": "", "notify-reload": "", "dbus": "", "idle": "", "bogus": "",
	} {
		got, err := runServiceType(in)
		if got != want || (want == "") != errors.As(err, new(usageError)) {
			t.Errorf("--service-type=%s: %q, %v; want %q", in, got, err, want)
		}
	}
}

// list-unit-files' filters and legend, with no daemon.
func TestListUnitFilesFilter(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"web1", "web2", "db"} {
		writeSvc(t, dir, n, "type = process\ncommand = /bin/true\n")
	}
	run := func(args ...string) string {
		f, err := parseListFilter(args)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		if rc := cmdListUnitFiles(&b, []string{dir}, f); rc != 0 {
			t.Fatalf("%q: rc %d", args, rc)
		}
		return b.String()
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "SERVICE  STATE\ndb       disabled\nweb1     disabled\nweb2     disabled\n\n3 service files listed.\n"},
		{[]string{"web*"}, "SERVICE  STATE\nweb1     disabled\nweb2     disabled\n\n2 service files listed.\n"},
		{[]string{"--no-legend"}, "db    disabled\nweb1  disabled\nweb2  disabled\n"},
		{[]string{"--legend=no", "db"}, "db  disabled\n"},
		{[]string{"--legend", "yes", "db"}, "SERVICE  STATE\ndb       disabled\n\n1 service files listed.\n"},
		{[]string{"--state=enabled"}, "SERVICE  STATE\n\n0 service files listed.\n"},
		{[]string{"--state=masked,disabled", "--no-legend", "w*2"}, "web2  disabled\n"},
		{[]string{"-t", "socket"}, "SERVICE  STATE\n\n0 service files listed.\n"},
		{[]string{"-t", "service", "--no-legend", "db"}, "db  disabled\n"},
	} {
		if got := run(c.args...); got != c.want {
			t.Errorf("list-unit-files %q:\n%s\nwant:\n%s", c.args, got, c.want)
		}
	}
}

// Against the real control server: show prints the systemd keys after
// everything else, several names a blank line apart; list filters by
// pattern and state; reset-failed with no name clears every service.
func TestSystemdCompatAgainstDaemon(t *testing.T) {
	set, conn := editTestDaemon(t)
	for _, n := range []string{"web1", "web2", "db"} {
		set.AddService(service.NewInternalService(set, n))
	}
	set.StartService(set.FindService("web1", false))
	quiet = true
	t.Cleanup(func() { quiet = false })

	keys := showFilter{props: []string{"Id", "ActiveState", "SubState", "NRestarts", "MainPID"}}
	const web1 = "Id=web1\nNRestarts=0\nActiveState=active\nSubState=exited\nMainPID=0\n"
	const web2 = "Id=web2\nNRestarts=0\nActiveState=inactive\nSubState=dead\nMainPID=0\n"
	for _, c := range []struct {
		names   []string
		want    string
		wantErr bool
	}{
		{[]string{"web1", "web2"}, web1 + "\n" + web2, false},
		{[]string{"web1"}, web1, false},
		// A blank line only between two services shown.
		{[]string{"nosuch", "web1"}, web1, true},
		{[]string{"web1", "nosuch"}, web1, true},
		{[]string{"web1", "nosuch", "web2"}, web1 + "\n" + web2, true},
	} {
		var b bytes.Buffer
		err := showEach(&b, conn, c.names, keys)
		if b.String() != c.want || (err != nil) != c.wantErr {
			t.Errorf("show %q: %v\n%q\nwant:\n%q", c.names, err, b.String(), c.want)
		}
	}
	var vb bytes.Buffer
	if err := showEach(&vb, conn, []string{"web1", "nosuch"}, showFilter{props: []string{"ActiveState"}, value: true}); err == nil || vb.String() != "active\n" {
		t.Errorf("show -p ActiveState --value web1 nosuch: %q, %v", vb.String(), err)
	}

	// Every key after slinit's own: the old lines keep their places.
	full := captureStdout(t, func() {
		if err := cmdShow(conn, "web1", showFilter{}); err != nil {
			t.Fatal(err)
		}
	})
	lines := strings.Split(strings.TrimSuffix(full, "\n"), "\n")
	first := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "ActiveState=") })
	// An internal service has no cgroup, so nothing comes between.
	if first < 1 || lines[0] != "Id=web1" || lines[first-1] != "FreezerState=running" {
		t.Errorf("systemd keys not after slinit's own:\n%s", full)
	}
	for _, l := range lines[first:] {
		k, _, _ := strings.Cut(l, "=")
		if !slices.Contains(systemdShowKeys, k) {
			t.Errorf("%s among the systemd keys", l)
		}
	}

	list := captureStdout(t, func() {
		if err := cmdListFiltered(conn, listFilter{patterns: []string{"web*"}, states: []string{"active"}}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(list, "web1") || strings.Contains(list, "web2") || strings.Contains(list, "db") {
		t.Errorf("list --state=active 'web*':\n%s", list)
	}

	if err := cmdResetFailedDispatch(conn, nil); err != nil {
		t.Errorf("reset-failed with no name: %v", err)
	}
	if err := cmdResetFailedDispatch(conn, []string{"web1", "nosuch"}); err == nil {
		t.Error("reset-failed web1 nosuch: no error for nosuch")
	}
}

// -t and --state need a value (they were refused before 4.15.0, so a
// missing one stays a usage error); help asks for the words they take.
func TestListFilterHelpAndMissingValue(t *testing.T) {
	for _, args := range [][]string{{"--state"}, {"-t"}, {"--type"}, {"web*", "--state"}} {
		if _, err := parseListFilter(args); !errors.As(err, new(usageError)) || !strings.Contains(err.Error(), "requires an argument") {
			t.Errorf("%q: %v, want a usage error", args, err)
		}
	}
	for _, c := range []struct {
		args              []string
		words             []string
		types, states     bool
		wantIn, wantNotIn string
	}{
		{[]string{"--state=help"}, listStateWords, false, true, "running\n", "socket"},
		{[]string{"--state", "failed,help"}, unitFileStateWords, false, true, "masked\n", "socket"},
		{[]string{"-t", "help"}, listStateWords, true, false, "service\nmount\n", "running"},
		{[]string{"--type=help", "--state=help"}, listStateWords, true, true, "timer\n", ""},
	} {
		f, err := parseListFilter(c.args)
		if err != nil || f.helpTypes != c.types || f.helpStates != c.states {
			t.Errorf("%q: %+v, %v", c.args, f, err)
			continue
		}
		var b bytes.Buffer
		printListHelp(&b, f, c.words)
		if !strings.Contains(b.String(), c.wantIn) || (c.wantNotIn != "" && strings.Contains(b.String(), c.wantNotIn)) {
			t.Errorf("%q printed:\n%s", c.args, b.String())
		}
	}
}

// run -E NAME takes the caller's value, as systemd-run's does; the empty
// string when the caller has none.
func TestRunSetenvPassthrough(t *testing.T) {
	t.Setenv("SLTEST_SET", "from caller")
	t.Setenv("SLTEST_EMPTY", "")
	for in, want := range map[string]string{
		"A=1":          "A=1",
		"A=":           "A=",
		"SLTEST_SET":   "SLTEST_SET=from caller",
		"SLTEST_EMPTY": "SLTEST_EMPTY=",
		"SLTEST_UNSET": "SLTEST_UNSET=",
		"--":           "--", // not a name: passed on as before
		"1X":           "1X",
	} {
		if got := runSetenv(in); got != want {
			t.Errorf("runSetenv(%q) = %q, want %q", in, got, want)
		}
	}
}

// -E does not take "--" (or an option) as its variable: that would
// swallow the end of run's options.
func TestRunDashEDoesNotSwallowDashDash(t *testing.T) {
	_, conn := editTestDaemon(t)
	for _, args := range [][]string{{"-E", "--", "/bin/true"}, {"-E", "--wait", "--", "/bin/true"}} {
		err := cmdRun(conn, args)
		if !errors.As(err, new(usageError)) || !strings.Contains(err.Error(), "-E requires") {
			t.Errorf("run %q: %v, want a usage error", args, err)
		}
	}
}
