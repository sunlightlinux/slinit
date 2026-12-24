package journald

import (
	"os"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

// Only root, or the daemon's own user, says that an entry is of a user
// instance's unit.
func TestUserUnitFromTrustedSenderOnly(t *testing.T) {
	for uid, want := range map[int]string{0: "web", os.Getuid(): "web", os.Getuid() + 4300: ""} {
		evt := &journal.Event{Ts: 1, Msg: "m", Unit: "web", UserUnit: "web", Transport: journal.TransportStdout}
		stampFromSCM(evt, credOOB(4300, uid))
		if evt.UserUnit != want || evt.Unit != want {
			t.Errorf("uid %d: unit %q, user unit %q; want %q for both", uid, evt.Unit, evt.UserUnit, want)
		}
	}
}
