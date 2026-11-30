package service

import (
	"errors"
	"slices"
	"testing"
)

// started adds a STARTED internal service with the given propagation.
func reloadSvc(t *testing.T, set *ServiceSet, name string, state ServiceState, to, from []string) Service {
	t.Helper()
	svc := NewInternalService(set, name)
	set.AddService(svc)
	svc.Record().state.Store(state)
	svc.Record().SetReloadPropagation(to, from)
	return svc
}

// recordReloads fakes the reload of each service, answering per name.
func recordReloads(answers map[string]ReloadOutcome) (*[]string, func(Service) (ReloadOutcome, error)) {
	var got []string
	return &got, func(s Service) (ReloadOutcome, error) {
		got = append(got, s.Name())
		out := answers[s.Name()]
		if out == ReloadFailed {
			return out, errors.New("reload-command exited 1")
		}
		return out, nil
	}
}

// systemd's PropagatesReloadTo=/ReloadPropagatedFrom=: a reload reaches
// what the service names and what names it, then on from there, each
// once (a cycle ends); a stopped service is left alone (try-reload) and
// passes nothing on, as does one that cannot be reloaded; one whose
// reload fails still passes it on (its job was queued in the same
// transaction).
func TestPropagateReload(t *testing.T) {
	set, _ := newTestSet()
	web := reloadSvc(t, set, "web", StateStarted, []string{"cache", "ghost"}, nil)
	reloadSvc(t, set, "cache", StateStarted, []string{"web", "cdn"}, nil) // a cycle back to web
	reloadSvc(t, set, "cdn", StateStarted, nil, nil)
	reloadSvc(t, set, "logs", StateStarted, nil, []string{"web"})                 // names web
	reloadSvc(t, set, "idle", StateStopped, nil, []string{"web"})                 // stopped
	reloadSvc(t, set, "after-idle", StateStarted, nil, []string{"idle"})          // only through idle
	reloadSvc(t, set, "plain", StateStarted, []string{"never"}, []string{"logs"}) // cannot be reloaded
	reloadSvc(t, set, "never", StateStarted, nil, nil)                            // only through plain
	reloadSvc(t, set, "broken", StateStarted, []string{"past-broken"}, []string{"cdn"})
	reloadSvc(t, set, "past-broken", StateStarted, nil, nil)
	reloadSvc(t, set, "unrelated", StateStarted, nil, nil)

	got, reload := recordReloads(map[string]ReloadOutcome{
		"plain": ReloadNotConfigured, "broken": ReloadFailed,
	})
	set.propagateReload(web, reload)
	slices.Sort(*got)
	want := []string{"broken", "cache", "cdn", "logs", "past-broken", "plain"}
	if !slices.Equal(*got, want) {
		t.Errorf("reloaded %q, want %q", *got, want)
	}
}

// Without propagation nothing is reached, and ReloadSignal does not
// start the background walk.
func TestReloadTargetsNone(t *testing.T) {
	set, _ := newTestSet()
	web := reloadSvc(t, set, "web", StateStarted, nil, nil)
	reloadSvc(t, set, "other", StateStarted, nil, []string{"elsewhere"})
	if got := set.reloadTargets(web); len(got) != 0 {
		t.Errorf("targets %v", got)
	}
}

func TestReloadPropagationShow(t *testing.T) {
	set, _ := newTestSet()
	svc := reloadSvc(t, set, "web", StateStopped, []string{"a", "b"}, []string{"c"})
	_, kv := showKV(t, svc)
	wantKV(t, kv, map[string]string{"PropagatesReloadTo": "a b", "ReloadPropagatedFrom": "c"})
}
