package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sync"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// Sessions and units get their objects, and sessions lose them again,
// while clients introspect. Run in a process of its own: the runtime ends
// one that it finds using a map from two sides at once.
func TestSessionsComeAndGoWhileIntrospected(t *testing.T) {
	const env = "SLINIT_TEST_OBJECTS_CHILD"
	if os.Getenv(env) == "" {
		cmd := exec.Command(os.Args[0], "-test.run", "^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), env+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			said := string(out)
			if m := regexp.MustCompile(`(?m)^(fatal error: .*|WARNING: DATA RACE)$`).FindString(said); m != "" {
				said = m
			}
			t.Fatalf("the daemon did not stay up: %v: %s", err, said)
		}
		return
	}
	calls := answeredCalls()
	server, client := dbustest.Pair(t, calls.CloseReceivedFDs()...)
	m := &manager{conn: server, inhibitors: newInhibitRegistry()}
	units := &systemd1Manager{conn: server, env: map[string]string{}, started: map[string]bool{}}

	stop := make(chan struct{})
	var asking, changing sync.WaitGroup
	for _, path := range []dbus.ObjectPath{"/", objPath, sessionPath("c1")} {
		asking.Add(1)
		go func() {
			defer asking.Done()
			for {
				select {
				case <-stop:
					return
				default:
					client.Object(busName, path).Call("org.freedesktop.DBus.Introspectable.Introspect", 0)
				}
			}
		}()
	}
	changing.Add(2)
	go func() {
		defer changing.Done()
		for i := range 1000 {
			id := fmt.Sprintf("c%d", i%4)
			m.registerSessionObject(SessionRecord{ID: id, UserID: 1000})
			m.unregisterSessionObject(id)
		}
	}()
	go func() {
		defer changing.Done()
		for i := range 1000 {
			name := fmt.Sprintf("x%d.service", i)
			units.registerUnitObject(name, dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/systemd1/unit/x%d_2eservice", i)))
		}
	}()
	changing.Wait()
	close(stop)
	asking.Wait()
}
