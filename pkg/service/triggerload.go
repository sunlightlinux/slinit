package service

import (
	"slices"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// chain-to, on-failure, on-success and upholds can name a service that is
// not loaded, and loading it can mean running init.d scripts. Those are run
// first, without the lock (PrepareLoad); the start is queued when they have
// been, and made then if it still applies. Any other start is made at once.

// triggerLoad is one such service, and the starts that wait for it.
type triggerLoad struct {
	starts []onFailureStart
	ready  bool // the scripts have been run
}

// startAfterLoad keeps st for later if its service is not loaded and loading
// it runs scripts, and reports whether it did. Caller holds queueMu.
func (ss *ServiceSet) startAfterLoad(st onFailureStart) bool {
	if l := ss.triggerLoads[st.name]; l != nil {
		if l.ready {
			return false
		}
		l.starts = append(l.starts, st)
		return true
	}
	p, ok := ss.loader.(interface{ LoadRunsScripts(string) bool })
	if !ok || ss.FindService(st.name, false) != nil || !p.LoadRunsScripts(st.name) {
		return false
	}
	l := &triggerLoad{starts: []onFailureStart{st}}
	if ss.triggerLoads == nil {
		ss.triggerLoads = map[string]*triggerLoad{}
	}
	ss.triggerLoads[st.name] = l
	crashguard.Go("service.startAfterLoad", func() {
		ss.PrepareLoad(st.name, false)
		ss.queueMu.Lock()
		defer ss.queueMu.Unlock()
		if ss.triggerLoads[st.name] != l {
			return // a shutdown has begun since
		}
		l.ready = true
		ss.onFailureQueue = append(ss.onFailureQueue, l.starts...)
		ss.processQueuesLocked()
		delete(ss.triggerLoads, st.name)
		ss.PokeInactive() // it counted as active
	})
	return true
}

// dropTriggerStarts forgets the starts of svc that wait for its scripts: a
// stop or release asked for since then comes after them. Caller holds queueMu.
func (ss *ServiceSet) dropTriggerStarts(svc Service) {
	for name, l := range ss.triggerLoads {
		if ss.FindService(name, false) == svc {
			l.starts = slices.Delete(l.starts, 0, len(l.starts))
		}
	}
}

// TriggerStartPending reports whether a start of svc waits for its scripts,
// which a stop drops.
func (ss *ServiceSet) TriggerStartPending(svc Service) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	for name, l := range ss.triggerLoads {
		if len(l.starts) > 0 && ss.FindService(name, false) == svc {
			return true
		}
	}
	return false
}
