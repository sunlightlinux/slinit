package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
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
		return unloadService(conn, name)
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
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return nil // the start says it if the name is not a valid one
	}
	frag := fetchShowKeys(conn, handle, "FragmentPath")["FragmentPath"]
	_ = unloadService(conn, name)
	return fmt.Errorf("a service '%s' exists (%s): choose another name", name, frag)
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
