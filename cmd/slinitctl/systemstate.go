package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// is-system-running: systemctl's one-word answer to "is the machine up",
// which boot scripts, CI and provisioning tools poll.
//
//	starting  the boot service has not reached STARTED yet
//	running   it has, and no service shows a failure
//	degraded  it has, and at least one service failed
//	stopping  the boot service is on its way down: a shutdown
//
// Exit status 0 for running only, as systemd. --wait blocks while the
// answer is "starting", which is how a script waits for the boot; a boot
// service that stopped without starting is "degraded", not "starting".

// listServices5 reads every loaded service's v5 status.
func listServices5(conn net.Conn) ([]control.SvcInfoEntry5, error) {
	if err := control.WritePacket(conn, control.CmdListServices5, nil); err != nil {
		return nil, err
	}
	var out []control.SvcInfoEntry5
	for {
		rply, payload, err := readReply(conn)
		if err != nil {
			return nil, err
		}
		if rply == control.RplyListDone {
			sort.SliceStable(out, func(i, j int) bool { return nameLess(out[i].Name, out[j].Name) })
			return out, nil
		}
		if rply != control.RplySvcInfo {
			return nil, fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
		}
		e, _, err := control.DecodeSvcInfo5(payload)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
}

// systemState computes the answer from the boot timing and the service
// list; failed names the services that make it degraded.
func systemState(conn net.Conn) (state string, failed []string, err error) {
	boot, err := fetchBootTime(conn)
	if err != nil {
		return "", nil, err
	}
	svcs, err := listServices5(conn)
	if err != nil {
		return "", nil, err
	}
	return classifySystem(boot, svcs)
}

// classifySystem is systemState's decision, apart from the wire.
func classifySystem(boot control.BootTimeInfo, svcs []control.SvcInfoEntry5) (string, []string, error) {
	for _, s := range svcs {
		if s.Name != boot.BootSvcName {
			continue
		}
		if s.Status.State == service.StateStopping ||
			s.Status.TargetState == service.StateStopped && s.Status.State != service.StateStopped {
			return "stopping", nil, nil
		}
	}
	var failed []string
	bootFailed := false
	for _, s := range svcs {
		if control.StatusShowsFailure(s.Status) {
			failed = append(failed, s.Name)
			bootFailed = bootFailed || s.Name == boot.BootSvcName
		}
	}
	if boot.BootReadyNs == 0 {
		// A boot service that failed to start is not "starting", which
		// --wait would wait on for ever, but the boot gone wrong it is
		// asked to report.
		if bootFailed {
			return "degraded", failed, nil
		}
		return "starting", nil, nil
	}
	if len(failed) > 0 {
		return "degraded", failed, nil
	}
	return "running", nil, nil
}

func cmdIsSystemRunning(conn net.Conn, args []string) error {
	wait := false
	for _, a := range args {
		switch a {
		case "--wait":
			wait = true
		default:
			return usagef("is-system-running: unknown argument %q (expected --wait)", a)
		}
	}
	// -w SECS bounds the wait, as it bounds every other reply.
	var deadline time.Time
	if waitTimeout > 0 {
		deadline = time.Now().Add(waitTimeout)
	}
	for {
		state, failed, err := systemState(conn)
		if err != nil {
			return err
		}
		if wait && state == "starting" && (deadline.IsZero() || time.Now().Before(deadline)) {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		// Only the word on stdout, as systemctl prints it, so
		// `[ "$(slinitctl is-system-running)" = degraded ]` works.
		if !quiet {
			fmt.Println(state)
			for _, n := range failed {
				fmt.Fprintf(os.Stderr, "failed: %s\n", n)
			}
		}
		if state != "running" {
			os.Exit(1)
		}
		return nil
	}
}

// cmdListFailed prints the services that show a failure, one per line,
// and exits 0 whether or not there are any: `list --failed`. f's
// patterns and -t select among them.
func cmdListFailed(conn net.Conn, f listFilter) error {
	svcs, err := listServices5(conn)
	if err != nil {
		return err
	}
	for _, s := range svcs {
		if control.StatusShowsFailure(s.Status) && f.selects(s.Name, s.Status) {
			fmt.Fprintf(&stdout, "%s (%s)\n", paint(colorRed, s.Name), stopReasonStr(s.Status.StopReason))
		}
	}
	return nil
}

// cmdStatusOverview is `slinitctl status` with no service: the system's
// state, as systemctl status prints at the top of its tree - the answer
// is-system-running gives, the services that make it degraded, how many
// are loaded and started, and how long the boot took.
func cmdStatusOverview(conn net.Conn, w io.Writer) error {
	boot, err := fetchBootTime(conn)
	if err != nil {
		return err
	}
	svcs, err := listServices5(conn)
	if err != nil {
		return err
	}
	printOverview(w, boot, svcs)
	return nil
}

func printOverview(w io.Writer, boot control.BootTimeInfo, svcs []control.SvcInfoEntry5) {
	state, failed, _ := classifySystem(boot, svcs)
	started := 0
	for _, s := range svcs {
		if s.Status.State == service.StateStarted {
			started++
		}
	}
	fmt.Fprintf(w, "    State: %s\n", state)
	if len(failed) > 0 {
		fmt.Fprintf(w, "   Failed: %d (%s)\n", len(failed), strings.Join(failed, ", "))
	}
	fmt.Fprintf(w, " Services: %d loaded, %d started\n", len(svcs), started)
	switch {
	case boot.BootReadyNs > 0 && boot.BootReadyNs >= boot.BootStartNs:
		fmt.Fprintf(w, "     Boot: %s reached in %s of userspace\n", boot.BootSvcName,
			time.Duration(boot.BootReadyNs-boot.BootStartNs).Round(time.Millisecond))
	case boot.BootSvcName != "":
		fmt.Fprintf(w, "     Boot: %s not started yet\n", boot.BootSvcName)
	}
	if boot.SoftReboots > 0 {
		fmt.Fprintf(w, "  Soft reboots: %d\n", boot.SoftReboots)
	}
}

// fetchBootTime asks for the boot-time report and reads it, in one
// packet or, from a daemon since 4.14.0 with thousands of services, in
// parts (control.ReadBootTime).
func fetchBootTime(conn net.Conn) (control.BootTimeInfo, error) {
	if err := control.WritePacket(conn, control.CmdBootTime, nil); err != nil {
		return control.BootTimeInfo{}, err
	}
	return control.ReadBootTime(func() (uint8, []byte, error) { return readReply(conn) })
}
