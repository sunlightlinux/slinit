package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// The user and group names a start has to look up: a run-as the loader could
// not resolve, and condition-user and condition-group. libc may ask a server
// for them (LDAP, sssd), and with none there it takes minutes: under queueMu,
// no other service started or stopped and no control request was answered
// meanwhile. They are looked up before the start does anything else, off the
// lock, as a state hook (hookNames): the service is STARTING, a stop ends it,
// a reload is refused. libc's own call goes on behind that (internal/nss).

// nameLookupTimeout bounds the look-ups of one start. A test shortens it.
var nameLookupTimeout = 30 * time.Second

// errNameLookupEnded: the final kill of a shutdown ended the look-up.
var errNameLookupEnded = errors.New("the look-up of its user and group names was ended")

// predicateID is the number p, a user or group predicate, is about, or
// false if that takes a look-up. root is 0 everywhere, as in systemd.
func (p Predicate) predicateID() (int, bool) {
	spec := strings.TrimSpace(p.Param)
	if p.Kind == PredUser {
		spec = strings.TrimPrefix(spec, "uid:")
	} else {
		spec = strings.TrimPrefix(spec, "gid:")
	}
	if spec == "root" {
		return 0, true
	}
	n, err := strconv.Atoi(spec)
	return n, err == nil
}

// looksUpName reports whether evaluating p takes the look-up of a name.
func (p Predicate) looksUpName() bool {
	if p.Kind != PredUser && p.Kind != PredGroup || strings.TrimSpace(p.Param) == "@system" {
		return false
	}
	_, known := p.predicateID()
	return !known
}

// startHookLocked starts a state hook of the service, whatever its type.
// False: one runs already. Caller holds queueMu.
func (sr *ServiceRecord) startHookLocked(kind hookKind,
	prepare func(ctx context.Context) func() error, then func(err error, cancelled bool)) bool {
	if stateHookBusy(sr.self) {
		return false
	}
	switch s := sr.self.(type) {
	case *ProcessService:
		s.startStateHookLocked(kind, prepare, then)
	case interface{ slot() *hookSlot }:
		s.slot().startHookLocked(sr, kind, prepare, then)
	default:
		return false
	}
	return true
}

func (s *hookSlot) slot() *hookSlot { return s }

// bringUpNamesLocked looks up the users and groups of the start, and goes on
// with rest, the rest of BringUp: here and now when there is no name to look
// up. False means the start failed. Caller holds queueMu.
func (sr *ServiceRecord) bringUpNamesLocked(rest func() bool) bool {
	spec := sr.runAsSpec
	preds := sr.predicates
	names := process.RunAsHasNames(spec)
	for _, p := range preds {
		names = names || p.looksUpName()
	}
	if !names {
		if spec != "" {
			uid, gid, err := process.ResolveRunAs(spec)
			if !sr.runAsResolved(uid, gid, err) {
				return false
			}
		}
		return rest()
	}

	var uid, gid uint32
	answers := make(map[int]predResult)
	if sr.startHookLocked(hookNames,
		func(ctx context.Context) func() error {
			return func() (err error) {
				ctx, cancel := context.WithTimeout(ctx, nameLookupTimeout)
				defer cancel()
				if spec != "" {
					if uid, gid, err = process.ResolveRunAsContext(ctx, spec); err != nil {
						return err
					}
				}
				for i, p := range preds {
					if !p.looksUpName() {
						continue
					}
					ok, why := p.evaluateCtx(ctx, nil)
					if ctx.Err() != nil {
						// No answer is not "another user": a negated
						// condition does not hold either.
						ok, why = false, fmt.Sprintf("the look-up of %q got no answer in time", p.Param)
					}
					answers[i] = predResult{ok, why}
				}
				return nil
			}
		},
		func(err error, cancelled bool) { sr.namesLookedUpLocked(uid, gid, err, cancelled, answers, rest) }) {
		return true
	}
	sr.services.logger.Error("Service '%s': start while a hook of it still runs", sr.serviceName)
	return false
}

// namesLookedUpLocked carries the start on once its names have been looked
// up. Caller holds queueMu.
func (sr *ServiceRecord) namesLookedUpLocked(uid, gid uint32, err error, cancelled bool,
	answers map[int]predResult, rest func() bool) {
	st := sr.state.Load()
	switch st {
	case StateStarting:
	case StateStarted:
		// A bgprocess launched again in place (smooth recovery).
	case StateStopping:
		// A stop came meanwhile, and waited for this.
		if s, ok := sr.self.(*ScriptedService); ok {
			s.startCalledOff = true
		}
		sr.services.AddTransitionQueue(sr.self)
		return
	default:
		return
	}
	if cancelled {
		err = errNameLookupEnded
	}
	if cancelled || sr.runAsSpec != "" {
		if !sr.runAsResolved(uid, gid, err) {
			sr.bringUpFailedLocked(st)
			return
		}
	}
	sr.nameAnswers = answers
	ok := rest()
	sr.nameAnswers = nil
	if !ok {
		sr.bringUpFailedLocked(st)
	}
}

// bringUpFailedLocked does what the caller of BringUp does when it fails:
// callBringUp, or a bgprocess's smooth recovery. Caller holds queueMu.
func (sr *ServiceRecord) bringUpFailedLocked(st ServiceState) {
	if s, ok := sr.self.(*BGProcessService); ok && st == StateStarted {
		s.handleUnexpectedTerminationLocked()
		return
	}
	sr.state.Store(StateStopping)
	sr.failedToStart(false, true)
}

// runAsResolved takes the answer for a run-as value the loader could not
// resolve, looked up again at start time, when a user created during boot
// (by slinit-sysusers, say) exists. Without one the start is refused, and
// why is logged: the alternative is the process running as slinit itself,
// root for PID 1. Caller holds queueMu.
func (sr *ServiceRecord) runAsResolved(uid, gid uint32, err error) bool {
	if err != nil {
		if sr.runAsSpec != "" {
			err = fmt.Errorf("%w; refusing to start rather than run as slinit's own user", err)
		}
		sr.services.logger.Error("Service '%s': %v", sr.serviceName, err)
		return false
	}
	if setter, ok := sr.self.(interface{ SetRunAs(uid, gid uint32) }); ok {
		setter.SetRunAs(uid, gid)
	}
	sr.runAsSpec = ""
	return true
}
