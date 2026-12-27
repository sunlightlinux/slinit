package service

import (
	"errors"
	"slices"
	"syscall"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// ReloadOutcome is how a reload-signal (slinitctl reload-signal,
// systemctl reload) ended; the control protocol answers with it.
type ReloadOutcome uint8

const (
	// ReloadDone: the reload-command succeeded and/or the reload-signal
	// was sent.
	ReloadDone ReloadOutcome = iota
	// ReloadNoPID: the service has no running process to reload.
	ReloadNoPID
	// ReloadNotConfigured: the service has neither a reload-command nor
	// a reload-signal.
	ReloadNotConfigured
	// ReloadFailed: the reload-command failed or the signal could not
	// be sent; the error says which.
	ReloadFailed
)

// SetReloadPropagation records propagates-reload-to and
// reload-propagated-from, systemd's PropagatesReloadTo= and
// ReloadPropagatedFrom=.
func (sr *ServiceRecord) SetReloadPropagation(to, from []string) {
	sr.reloadTo, sr.reloadFrom = to, from
}

// ReloadSignal reloads svc: its reload-command, then its reload-signal
// (service/reload.go). A reload that reached the service is then
// propagated, in the background, to the services svc names in
// propagates-reload-to and to those naming svc in
// reload-propagated-from, and on from them: systemd queues a try-reload
// for each in the same transaction, so a stopped one is left alone, a
// failure there is logged and changes nothing for svc, and the caller
// does not wait for them.
func (ss *ServiceSet) ReloadSignal(svc Service) (ReloadOutcome, error) {
	out, err := ss.reloadSignalOne(svc)
	if out == ReloadDone || out == ReloadFailed {
		if targets := ss.reloadTargets(svc); len(targets) > 0 {
			crashguard.Go2("service.ReloadSignal/propagateReload", ss.propagateReload, svc, ss.reloadSignalOne)
		}
	}
	return out, err
}

// reloadSignalOne is one service's reload, as the reload-signal command
// has always done it.
func (ss *ServiceSet) reloadSignalOne(svc Service) (ReloadOutcome, error) {
	rec := svc.Record()
	// Read under the graph lock: a reload rewrites it there.
	var sig syscall.Signal
	ss.WithGraphLock(func() { sig = rec.ReloadSignal() })

	// reload-notify: the reload is over when the service says so, after
	// the reload-command or the signal, whichever does the asking;
	// slinitctl follows it in show's ReloadState. Noted before either
	// runs, so a RELOADING=1 sent at once is not missed.
	notify := rec.ReloadNotify()
	if notify {
		rec.NoteReloadSignalled()
	}
	// A reload-command runs first, and the reload-signal, if any,
	// follows one that succeeded.
	rec.beginReloadCommand()
	hasPID, err := ss.RunReloadCommand(svc)
	ended := rec.endReloadCommand()
	commandRan := !errors.Is(err, ErrNoReloadCommand)
	if commandRan {
		if !hasPID {
			rec.ForgetReload()
			return ReloadNoPID, nil
		}
		if err != nil {
			rec.ForgetReload()
			return ReloadFailed, err
		}
		// reload-notify: the service may have reported the reload while
		// the command ran, and then no signal is sent, as systemd skips
		// it. A READY=1 that ended it leaves the post command to run now;
		// a RELOADING=1 alone has it under way, and the READY=1 to come
		// runs the post command (finishReloadNotify).
		if ended {
			return ss.runReloadPost(svc)
		}
		// With remain-after-exit nobody is there to signal, nor to report
		// the end of the reload: the command was the reload.
		if ss.hasExited(svc) {
			if notify && !rec.reloadState.CompareAndSwap(reloadSignalled, reloadDone) &&
				!rec.reloadState.CompareAndSwap(reloadReloading, reloadDone) {
				return ReloadDone, nil // its end has (endReloadExitedLocked)
			}
			return ss.runReloadPost(svc)
		}
		if notify && rec.reloadState.Load() != reloadSignalled {
			return ReloadDone, nil
		}
		if sig == 0 {
			return ss.reloadPost(svc)
		}
	} else if sig == 0 {
		rec.ForgetReload()
		return ReloadNotConfigured, nil
	}
	send := ss.SignalService
	if ss.hasExited(svc) {
		send = ss.SignalServiceMain // not what the process left behind
	}
	if hasPID, err := send(svc, sig); !hasPID || err != nil {
		if !hasPID && commandRan && ss.goesOnWithoutMain(svc) {
			return ss.reloadPost(svc) // the command was the reload
		}
		rec.ForgetReload()
		if !hasPID {
			return ReloadNoPID, nil
		}
		return ReloadFailed, err
	}
	return ss.reloadPost(svc)
}

// goesOnWithoutMain reports whether svc is up with its main process gone
// (exit-type = cgroup). With signal-process-only a signal has nobody to go
// to then.
func (ss *ServiceSet) goesOnWithoutMain(svc Service) bool {
	ps, ok := svc.(*ProcessService)
	if !ok {
		return false
	}
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	return ps.state.Load() == StateStarted && ps.pid <= 0 && ps.drain != nil
}

// hasExited is ServiceRecord.hasExited.
func (ss *ServiceSet) hasExited(svc Service) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	return svc.Record().hasExited()
}

// reloadPost ends a reload that reached the service with its
// reload-post-command (ExecReloadPost=), whose failure is the reload's,
// as in systemd. With reload-notify the reload is over only when the
// service says so, so the command waits for that (reloadNotifyDone).
func (ss *ServiceSet) reloadPost(svc Service) (ReloadOutcome, error) {
	if svc.Record().ReloadNotify() {
		return ReloadDone, nil
	}
	return ss.runReloadPost(svc)
}

// runReloadPost runs the reload-post-command of a reload that reached
// the service. One no longer running by then has had its reload; the
// command is not run, and that is logged.
func (ss *ServiceSet) runReloadPost(svc Service) (ReloadOutcome, error) {
	hasPID, err := ss.RunReloadPostCommand(svc)
	switch {
	case errors.Is(err, ErrNoReloadCommand):
	case !hasPID:
		ss.logger.Info("Service '%s': not running any more, reload-post-command not run", svc.Name())
	case err != nil:
		return ReloadFailed, err
	}
	return ReloadDone, nil
}

// reloadNotifyDone runs svc's reload-post-command once its READY=1 has
// ended a reload-notify reload. Nobody waits for it by then, so a
// failure is logged.
func (ss *ServiceSet) reloadNotifyDone(svc Service) {
	if _, err := ss.RunReloadPostCommand(svc); err != nil && !errors.Is(err, ErrNoReloadCommand) {
		ss.logger.Error("Service '%s': %v", svc.Name(), err)
	}
}

// reloadTargets are the loaded services a reload of svc reaches
// directly: those it names in propagates-reload-to and those naming it
// in reload-propagated-from. A name that is not loaded is skipped, as
// systemd skips a unit that is not there.
func (ss *ServiceSet) reloadTargets(svc Service) []Service {
	var out []Service
	add := func(s Service) {
		if s != nil && s != svc && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	ss.WithGraphLock(func() {
		for _, name := range svc.Record().reloadTo {
			add(ss.FindService(name, false))
		}
		for _, s := range ss.ListServices() {
			if slices.ContainsFunc(s.Record().reloadFrom, func(n string) bool { return ss.FindService(n, false) == svc }) {
				add(s)
			}
		}
	})
	return out
}

// propagateReload reloads, with reload, every service a reload of from
// reaches, each once however many paths lead to it (a cycle included).
// Only a STARTED service is reloaded, systemd's try-reload. One whose
// reload fails is logged and passes it on, as systemd queued the whole
// chain before any of it ran; one that cannot be reloaded (no
// reload-command or -signal, no process) is logged and passes nothing
// on, as systemd's "not applicable".
func (ss *ServiceSet) propagateReload(from Service, reload func(Service) (ReloadOutcome, error)) {
	seen := []Service{from}
	queue := []Service{from}
	for len(queue) > 0 {
		src := queue[0]
		queue = queue[1:]
		for _, t := range ss.reloadTargets(src) {
			if slices.Contains(seen, t) {
				continue
			}
			seen = append(seen, t)
			if t.State() != StateStarted {
				continue
			}
			out, err := reload(t)
			switch out {
			case ReloadDone:
				ss.logger.Info("Service '%s': reloaded with '%s'", t.Name(), src.Name())
			case ReloadNotConfigured:
				ss.logger.Error("Service '%s': reload from '%s' not propagated: it has no reload-command or reload-signal",
					t.Name(), src.Name())
				continue
			case ReloadNoPID:
				ss.logger.Info("Service '%s': reload from '%s' not propagated: it has no process to reload",
					t.Name(), src.Name())
				continue
			case ReloadFailed:
				ss.logger.Error("Service '%s': reload propagated from '%s' failed: %v", t.Name(), src.Name(), err)
			}
			queue = append(queue, t)
		}
	}
}
