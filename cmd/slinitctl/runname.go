package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// claimRunName makes sure that a service started as name is the one run is
// about to write at path, and that it takes nobody's place: with another
// loaded under the name, that one was started and the command never ran,
// and one not loaded was hidden by the new file until the next boot. An
// earlier transient service of the name that has stopped is unloaded.
func claimRunName(conn net.Conn, name, path string, searched []string) error {
	body, err := showBody(conn, name)
	if err == nil {
		show := showLines(body)
		state, frag := show["State"], show["FragmentPath"]
		if filepath.Clean(frag) != path {
			return fmt.Errorf("a service '%s' exists (%s): choose another name", name, frag)
		}
		if state != "STOPPED" {
			return fmt.Errorf("the transient service '%s' of an earlier run is %s: stop it first, or choose another name (with --collect it is unloaded once it ends)", name, state)
		}
		// Stopped, but waiting: its command would never run.
		for _, k := range []string{"OnCalendar", "MonotonicNextElapseTimestamp", "OnClockChange", "OnTimezoneChange", "StartOnPath"} {
			if show[k] != "" {
				return fmt.Errorf("the transient service '%s' of an earlier run has a timer or a path that is to start it (slinitctl list-timers, list-paths): unload it first (slinitctl unload %s), or choose another name", name, name)
			}
		}
		return unloadService(conn, name, unloadPatience)
	}
	if !errors.Is(err, errNotLoaded) {
		return err
	}
	for _, d := range searched {
		if p := filepath.Join(d, name); p != path {
			if _, err := os.Lstat(p); err == nil {
				return fmt.Errorf("a service '%s' exists (%s): choose another name", name, p)
			}
		}
	}
	if _, err := os.Lstat(path); err == nil {
		return nil // left by an earlier run
	}
	// A systemd unit or an init script the daemon would load by the name.
	loaded, listErr := listServices5(conn)
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return nil // the start says it if the name is not a valid one
	}
	frag := fetchShowKeys(conn, handle, "FragmentPath")["FragmentPath"]
	if listErr == nil {
		unloadNew(conn, handle, loaded)
	} else {
		_ = unloadService(conn, name, unloadPatience)
	}
	return fmt.Errorf("a service '%s' exists (%s): choose another name", name, frag)
}

// unloadNew unloads the service h and what its load brought in: those it
// depends on that are not among before.
func unloadNew(conn net.Conn, h uint32, before []control.SvcInfoEntry5) {
	any := func(service.DependencyType) bool { return true }
	seen := map[uint32]bool{h: true}
	var names []string
	for queue := []uint32{h}; len(queue) > 0; queue = queue[1:] {
		name, err := handleName(conn, queue[0])
		if err != nil || slices.ContainsFunc(before, func(e control.SvcInfoEntry5) bool { return e.Name == name }) {
			continue
		}
		names = append(names, name)
		deps, _ := queryDependencies(conn, queue[0], any)
		for _, d := range deps {
			if !seen[d] {
				seen[d] = true
				queue = append(queue, d)
			}
		}
	}
	// One that another of them depends on goes after that one.
	for more := true; more; {
		n := len(names)
		names = slices.DeleteFunc(names, func(name string) bool { return unloadService(conn, name, unloadPatience) == nil })
		more = len(names) > 0 && len(names) < n
	}
}

func showLines(body string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(body, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			if _, twice := out[k]; !twice {
				out[k] = v
			}
		}
	}
	return out
}
