package service

import (
	"errors"
	"slices"
	"syscall"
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
			go ss.propagateReload(svc, ss.reloadSignalOne)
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
	if rec.ReloadNotify() {
		rec.NoteReloadSignalled()
	}
	// A reload-command runs first, and the reload-signal, if any,
	// follows one that succeeded.
	hasPID, err := ss.RunReloadCommand(svc)
	if !errors.Is(err, ErrNoReloadCommand) {
		if !hasPID {
			rec.ForgetReload()
			return ReloadNoPID, nil
		}
		if err != nil {
			rec.ForgetReload()
			return ReloadFailed, err
		}
		if sig == 0 {
			return ReloadDone, nil
		}
	} else if sig == 0 {
		rec.ForgetReload()
		return ReloadNotConfigured, nil
	}
	if hasPID, err := ss.SignalService(svc, sig); !hasPID || err != nil {
		rec.ForgetReload()
		if !hasPID {
			return ReloadNoPID, nil
		}
		return ReloadFailed, err
	}
	return ReloadDone, nil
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
			if slices.Contains(s.Record().reloadFrom, svc.Name()) {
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
