package main

import (
	"fmt"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"
)

func cmdStop(opts Options) int {
	crit, err := matchCriteriaFrom(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitBadUsage
	}

	pids, err := FindMatchingPIDs(crit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitInsufficientPri
	}
	if len(pids) == 0 {
		writeMsg(opts, "no matching process")
		if opts.SignalOnly && !opts.OKnodo {
			return exitAlready
		}
		if opts.OKnodo || opts.PidFile == "" {
			return exitOK
		}
		// Pidfile was named but its target is gone: LSB "5 not running".
		if _, err := os.Stat(opts.PidFile); err == nil {
			return exitStalePidfile
		}
		return exitOK
	}

	if opts.Test {
		writeMsg(opts, "would stop pids %v with %s", pids, signalName(opts.Signal))
		return exitOK
	}

	schedule, err := buildSchedule(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitBadUsage
	}

	final := exitOK
	gone := map[int]bool{}
	for _, r := range stopAll(pids, crit, schedule, opts) {
		if r.err != nil {
			fmt.Fprintf(os.Stderr, "stop pid=%d: %v\n", r.pid, r.err)
			final = exitInsufficientPri
		}
		// --retry 0 does not wait to see: OpenRC removes the pidfile then,
		// but not with --oknodo.
		gone[r.pid] = r.gone || opts.Retry != "" && !opts.OKnodo && schedule[0].Timeout == noWait
	}

	// Best-effort pidfile cleanup once the last matching pid is gone.
	if opts.PidFile != "" && final == exitOK && !opts.SignalOnly {
		if pid, err := readPIDFile(opts.PidFile); err == nil && pid > 0 && (gone[pid] || !processAlive(pid)) {
			_ = os.Remove(opts.PidFile)
		}
	}
	return final
}

// stopResult is how the schedule ended for one process.
type stopResult struct {
	pid  int
	gone bool
	err  error
}

// stopAll runs the schedule on all of pids side by side, as OpenRC sends
// a signal to all of them and then waits. One after the other, each could
// take the whole of the schedule, and the last ones were left to run on
// without the first.
func stopAll(pids []int, crit MatchCriteria, schedule []Step, opts Options) []stopResult {
	results := make([]stopResult, len(pids))
	var wg sync.WaitGroup
	for i, pid := range pids {
		o := opts
		o.Progress = opts.Progress && i == 0 // one row of dots
		wg.Go(func() {
			t, ok := openTarget(pid)
			defer t.close()
			// Looked at again now that the pid cannot change hands: it
			// may have since the search.
			if !ok || !processMatches(pid, crit) {
				results[i] = stopResult{pid: pid, gone: true}
				return
			}
			err := runSchedule(t, schedule, o)
			results[i] = stopResult{pid: pid, gone: !t.alive(), err: err}
		})
	}
	wg.Wait()
	return results
}

func buildSchedule(opts Options) ([]Step, error) {
	if opts.Retry == "" {
		// OpenRC's default schedule: the signal, then up to 5 s for
		// the process to go. With --oknodo, as OpenRC's schedule "0",
		// send it and return. A zero Timeout means "wait forever".
		if opts.OKnodo || opts.SignalOnly {
			return []Step{{Signal: opts.Signal, Timeout: noWait}}, nil
		}
		return []Step{{Signal: opts.Signal, Timeout: 5 * time.Second}}, nil
	}
	return ParseRetry(opts.Retry, opts.Signal)
}

func runSchedule(t target, schedule []Step, opts Options) error {
	repeatAt := -1
	for i := 0; i < len(schedule); i++ {
		step := schedule[i]
		if step.Repeat {
			repeatAt = i + 1
			continue
		}
		// Last step of the schedule, and nothing to start again from.
		last := i == len(schedule)-1 && repeatAt < 0
		if step.Signal != 0 {
			if opts.Verbose {
				writeMsg(opts, "sending %s to pid=%d", signalName(step.Signal), t.pid)
			}
			if err := t.signal(step.Signal); err != nil {
				if err == syscall.ESRCH {
					return nil
				}
				if err == syscall.EPERM {
					return fmt.Errorf("kill: %w", err)
				}
				return fmt.Errorf("kill(%s): %w", signalName(step.Signal), err)
			}
		}
		switch step.Timeout {
		case noWait:
			return nil
		case sendOnly:
			if !last {
				break
			}
			if waitExitProgress(t, sendOnlyGrace, false) {
				return nil
			}
			return fmt.Errorf("did not exit after %s (end of --retry schedule)", signalName(step.Signal))
		default:
			if waitExitProgress(t, step.Timeout, opts.Progress) {
				return nil
			}
			// Timed out; move to next step. Last step timing out is a fail.
			if last {
				return fmt.Errorf("did not exit after %s within %s", signalName(step.Signal), step.Timeout)
			}
		}
		if i == len(schedule)-1 && repeatAt >= 0 {
			i = repeatAt - 1 // the loop's i++ lands on repeatAt
		}
	}
	return nil
}

func cmdStatus(opts Options) int {
	crit, err := matchCriteriaFrom(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitBadUsage
	}
	pids, err := FindMatchingPIDs(crit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitInsufficientPri
	}
	if len(pids) > 0 {
		if !opts.Quiet {
			for _, p := range pids {
				fmt.Println(p)
			}
		}
		return exitOK
	}
	// LSB semantics: PID file exists but process gone → 1; otherwise 3.
	if opts.PidFile != "" {
		if _, err := os.Stat(opts.PidFile); err == nil {
			return exitAlready
		}
	}
	return exitUnsupported
}

func signalName(sig syscall.Signal) string {
	for name, s := range signalNames {
		if s == sig {
			return "SIG" + name
		}
	}
	return strconv.Itoa(int(sig))
}

// lookupPrimaryGID is the passwd gid of a user name or numeric uid
// (--chuid 51 took the caller's gid, root's, when only names resolved).
func lookupPrimaryGID(userSpec string) (int, error) {
	u, err := lookupUser(userSpec)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(u.Gid)
}
