package main

import (
	"fmt"
	"os"
	"time"

	"github.com/sunlightlinux/slinit/internal/logindpower"
)

// A user who is not root cannot open slinit's control socket: the request
// goes to the login manager, as systemd's commands of these names send
// it (see internal/logindpower). Root keeps talking to slinit itself.

// geteuid is a variable for the tests.
var geteuid = os.Geteuid

// asksLogind says whether this call goes to the login manager first: the
// caller is not root, and nothing on the command line names another way
// (the minimal and the direct shutdown are root's, a passed socket is the
// caller's own way to slinit).
func asksLogind(o options) bool {
	if geteuid() == 0 || o.forceMode || o.sysShutdown || o.useCFD || o.warnOnly {
		return false
	}
	return logindpower.Handles(o.shutdownType)
}

// shutdownViaLogind asks the login manager for an immediate shutdown.
// handled is false when there is no login manager to ask.
func shutdownViaLogind(o options, message string) (handled bool, err error) {
	return logindpower.Now(o.shutdownType, message, o.noWall)
}

// scheduleViaLogind asks the login manager to schedule a shutdown at
// now+delay, or with cancel to cancel the pending one.
func scheduleViaLogind(o options, delay time.Duration, message string, cancel bool, now time.Time) (handled bool, err error) {
	if cancel {
		handled, was, err := logindpower.Cancel()
		if !handled || err != nil {
			return handled, err
		}
		if was {
			fmt.Println("Scheduled shutdown cancelled.")
		} else {
			fmt.Println("No shutdown is scheduled.")
		}
		return true, nil
	}
	at := now.Add(delay)
	handled, err = logindpower.Schedule(o.shutdownType, at, message, o.noWall)
	if handled && err == nil {
		fmt.Printf("Shutdown (%s) scheduled for %s; use 'shutdown -c' to cancel.\n",
			shutdownVerb(o.shutdownType), at.Format("Mon 2006-01-02 15:04"))
	}
	return handled, err
}
