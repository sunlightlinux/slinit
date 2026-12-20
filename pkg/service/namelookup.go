package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/internal/nss"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// The user and group names a start has to look up: a run-as the loader could
// not resolve, supplementary-groups it got no answer about, and condition-user
// and condition-group. libc may ask a server
// for them (LDAP, sssd), and with none there it takes minutes: under queueMu,
// no other service started or stopped and no control request was answered
// meanwhile. They are looked up before the start does anything else, off the
// lock, as a state hook (hookNames): the service is STARTING, a stop ends it,
// a reload is refused. libc's own call goes on behind that (internal/nss).

// nameLookupTimeout bounds the look-ups of one start. A test shortens it.
// A look-up of a name that is being looked up already waits for that one and
// then for its own (internal/nss): a database that takes more than half of
// this for an answer can fail such a start.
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
// with bringUp, the rest of it: here and now when there is no name to look
// up. False means the start failed. Caller holds queueMu.
//
// The paths of its predicates that may get no answer come after the names,
// before the rest (predicatePathsLocked).
func (sr *ServiceRecord) bringUpNamesLocked(bringUp func() bool) bool {
	rest := func() bool { return sr.predicatePathsLocked(bringUp) }
	preds := sr.predicates
	ids := sr.idsWanted()
	names := process.RunAsHasNames(ids.runAs) || ids.groupSpecs != nil || ids.envLookup != nil
	for _, p := range preds {
		names = names || p.looksUpName()
	}
	if !names {
		err := ids.resolve(context.Background())
		return sr.idsResolved(ids, err) && rest()
	}

	answers := make(map[int]predResult)
	if sr.startHookLocked(hookNames,
		func(ctx context.Context) func() error {
			return func() (err error) {
				ctx, cancel := context.WithTimeout(ctx, nameLookupTimeout)
				defer cancel()
				if err = ids.resolve(ctx); err != nil {
					return err
				}
				for i, p := range preds {
					if !p.looksUpName() {
						continue
					}
					ok, why := p.evaluateCtx(ctx, nil)
					answers[i] = predResult{ok, why}
				}
				return nil
			}
		},
		func(err error, cancelled bool) { sr.namesLookedUpLocked(ids, err, cancelled, answers, rest) }) {
		return true
	}
	sr.services.logger.Error("Service '%s': start while a hook of it still runs", sr.serviceName)
	return false
}

// namesLookedUpLocked carries the start on once its names have been looked
// up. Caller holds queueMu.
func (sr *ServiceRecord) namesLookedUpLocked(ids *startIDs, err error, cancelled bool,
	answers map[int]predResult, rest func() bool) {
	sr.hookGoesOnLocked(func() bool {
		if cancelled {
			err = errNameLookupEnded
		}
		if !sr.idsResolved(ids, err) {
			return false
		}
		sr.nameAnswers = answers
		defer func() { sr.nameAnswers = nil }()
		return rest()
	})
}

// hookGoesOnLocked goes on with a start where a state hook of it is done:
// with rest, unless a stop came meanwhile and waited for the hook. Caller
// holds queueMu.
func (sr *ServiceRecord) hookGoesOnLocked(rest func() bool) {
	st := sr.state.Load()
	switch st {
	case StateStarting:
	case StateStarted:
		// A bgprocess launched again in place (smooth recovery).
	case StateStopping:
		if s, ok := sr.self.(*ScriptedService); ok {
			s.startCalledOff = true
		}
		sr.services.AddTransitionQueue(sr.self)
		return
	default:
		return
	}
	if !rest() {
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

// startIDs is what a start has to look up for run-as and
// supplementary-groups, and what it found.
type startIDs struct {
	runAs      string   // "" for nothing to look up
	groupSpecs []string // nil likewise
	// For load-options = export-passwd-vars; nil likewise.
	envLookup func(ctx context.Context) (map[string]string, error)

	uid, gid      uint32
	user          *user.User // who run-as is, if that took a look-up
	groups        []uint32
	unknownGroups []string
	env           map[string]string
	envErr        error
}

// IDsPending reports whether the loader left run-as or supplementary-groups
// to the start.
func (sr *ServiceRecord) IDsPending() bool { return sr.runAsSpec != "" || sr.groupSpecs != nil }

// runAsUnresolved is an error when a reload of the running service gave it a
// run-as or supplementary-groups that did not resolve, and the ids it has are
// of the configuration before. What launches a process without a start, a
// smooth recovery or an on-demand client, has to end the run then: only a
// start looks them up again. Caller holds queueMu.
func (sr *ServiceRecord) runAsUnresolved() error {
	switch {
	case !sr.RunAsInForce():
		return fmt.Errorf("run-as %q did not resolve when the service was reloaded", sr.runAsSpec)
	case !sr.GroupsInForce():
		return fmt.Errorf("supplementary-groups %q did not resolve when the service was reloaded", sr.groupSpecs)
	}
	return nil
}

// idsWanted returns what the loader could not look up. A bgprocess launched
// again within its run keeps the ids it has if they are in force still, as a
// process does. Caller holds queueMu.
func (sr *ServiceRecord) idsWanted() *startIDs {
	ids := &startIDs{runAs: sr.runAsSpec, groupSpecs: sr.groupSpecs, envLookup: sr.loadEnvLookup}
	if sr.state.Load() == StateStarted {
		ids.envLookup = nil
		if sr.runAsKept {
			ids.runAs = ""
		}
		if sr.groupsKept {
			ids.groupSpecs = nil
		}
	}
	return ids
}

// resolve looks ids up, when a user created during boot (by slinit-sysusers,
// say) exists. It needs no lock.
func (ids *startIDs) resolve(ctx context.Context) (err error) {
	if ids.runAs != "" {
		if ids.uid, ids.gid, ids.user, err = process.ResolveRunAsUser(ctx, ids.runAs); err != nil {
			return fmt.Errorf("%w; refusing to start rather than run as slinit's own user", err)
		}
	}
	if ids.groupSpecs != nil {
		if ids.groups, ids.unknownGroups, err = process.ResolveGroups(ctx, ids.groupSpecs); err != nil {
			return fmt.Errorf("%w; refusing to start without them", err)
		}
	}
	if ids.envLookup != nil {
		ids.env, ids.envErr = ids.envLookup(ctx)
	}
	return nil
}

// idsResolved installs what resolve found. With an error the start is
// refused, and why is logged: the alternative is the process running as
// slinit itself, root for PID 1. Caller holds queueMu.
func (sr *ServiceRecord) idsResolved(ids *startIDs, err error) bool {
	if err != nil {
		sr.services.logger.Error("Service '%s': %v", sr.serviceName, err)
		return false
	}
	if ids.runAs != "" {
		if s, ok := sr.self.(interface{ SetRunAs(uid, gid uint32) }); ok {
			s.SetRunAs(ids.uid, ids.gid)
			sr.SetRunAsUser(ids.user)
		}
		sr.SetRunAsSpec("", false)
	}
	if ids.groupSpecs != nil {
		for _, g := range ids.unknownGroups {
			logWarn(sr.services.logger, "Service '%s': supplementary-groups: group %q unresolved, skipped", sr.serviceName, g)
		}
		if s, ok := sr.self.(interface{ SetSupplementaryGroups(gids []uint32) }); ok {
			s.SetSupplementaryGroups(ids.groups)
		}
		sr.SetGroupSpecs(nil, false)
	}
	if ids.envLookup != nil && ids.envErr != nil && !nss.NotFound(ids.envErr) {
		// No answer. Those the load found, if any, are of this run-as: a
		// reload to another takes them away.
		if len(sr.LoadEnv(sr.loadEnvNames...)) == 0 {
			logWarn(sr.services.logger, "Service '%s': started without the variables of export-passwd-vars: %v", sr.serviceName, ids.envErr)
		}
	} else if ids.envLookup != nil {
		// Not those of the run before, should there be none now.
		vars := sr.LoadEnv()
		for _, n := range sr.loadEnvNames {
			delete(vars, n)
		}
		maps.Copy(vars, ids.env)
		sr.SetLoadEnv(vars)
		if ids.envErr == nil { // else no such user, as a number may have
			sr.SetLoadEnvLookup(nil, nil)
		}
	}
	return true
}
