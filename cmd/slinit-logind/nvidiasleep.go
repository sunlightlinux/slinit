package main

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

// HandleNvidiaSleep=, elogind's (sleep.c, nvidia_sleep).
//
// The proprietary NVIDIA driver loses video memory across a suspend
// unless it is told first, by writing "suspend" or "hibernate" to
// /proc/driver/nvidia/suspend, and "resume" after. Its package ships a
// system-sleep script that does this (nvidia-sleep.sh), which PID 1 runs
// with the other hooks; the key is for an older driver that ships none.
// The elogind man page says not to set it when the script is installed,
// as both would then write.
//
// As elogind does it: the driver file is opened before anything else,
// and a sleep that cannot open it is refused; the active session's VT is
// left for VT 63 so no graphical client holds the GPU, the driver told,
// and after the wake the driver told "resume" and the VT given back. A
// write that fails is logged and the sleep goes on, as in elogind.
//
// Here it happens around the request to PID 1, so before the sleep hooks
// and after them, where elogind's is between them and the kernel write.
// That is where systemd's nvidia-suspend.service and nvidia-resume.service
// put it, around systemd-suspend.service, which runs the hooks.

// nvidiaSuspendPath is the driver's control file; nvidiaChvt switches
// VT; nvidiaSessions lists the sessions. Variables for the tests.
var (
	nvidiaSuspendPath = "/proc/driver/nvidia/suspend"
	nvidiaChvt        = activateVT
	nvidiaSessions    = loadSessionRecords
	nvidiaWriteString = func(f *os.File, s string) error {
		_, err := f.WriteString(s)
		return err
	}
)

// nvidiaParkVT is where elogind parks the console while the GPU sleeps.
const nvidiaParkVT = 63

// nvidiaWriteTimeout bounds one write to the driver, which saves video
// memory before it returns: seconds, but not for ever. elogind waits for
// ever. A variable for the tests.
var nvidiaWriteTimeout = 60 * time.Second

// nvidiaSleepVT is the VT to give back after the sleep, or 0: the first
// active session with a VT of the user who asked for the sleep; when
// root asked, or nobody did (a key, the lid), and root has none, of the
// first user with one (logind-dbus.c, scheduled_sleep_uid).
func nvidiaSleepVT(recs []SessionRecord, uid uint32) uint32 {
	find := func(match func(SessionRecord) bool) uint32 {
		for _, r := range recs {
			if r.VTNr > 0 && r.VTNr < nvidiaParkVT && sessionIsActive(r) && match(r) {
				return r.VTNr
			}
		}
		return 0
	}
	if vt := find(func(r SessionRecord) bool { return r.UserID == uid }); vt != 0 || uid != 0 {
		return vt
	}
	return find(func(SessionRecord) bool { return true })
}

// nvidiaIdle is false from a HandleNvidiaSleep request until its last
// write to the driver has answered, late ones included.
var nvidiaIdle = func() *atomic.Bool { b := &atomic.Bool{}; b.Store(true); return b }()

// nvidiaWrite writes word to the driver, bounded by nvidiaWriteTimeout.
// A write still running then (timedOut) is left to finish, and late is
// called with its result when it does; f is then late's to close.
func nvidiaWrite(f *os.File, word string, late func(error)) (timedOut bool, err error) {
	done := make(chan error, 1)
	go func() {
		done <- nvidiaWriteString(f, word+"\n")
	}()
	t := time.NewTimer(nvidiaWriteTimeout)
	defer t.Stop()
	select {
	case err := <-done:
		return false, err
	case <-t.C:
		go func() { late(<-done) }()
		return true, fmt.Errorf("%q: no answer from %s within %s", word, nvidiaSuspendPath, nvidiaWriteTimeout)
	}
}

// nvidiaSuspend tells the driver the machine is about to sleep in state
// and returns what tells it the machine is back. With HandleNvidiaSleep
// off it does nothing. An error refuses the sleep.
func (m *manager) nvidiaSuspend(state string, uid uint32) (resume func(), derr *dbus.Error) {
	if !m.sleepConf().HandleNvidiaSleep {
		return func() {}, nil
	}
	// A write that outran its bound is still owed its answer (and then a
	// "resume"): a new sleep's "suspend" could land before that late
	// "resume", leaving the GPU awake while the machine sleeps.
	if !nvidiaIdle.CompareAndSwap(true, false) {
		return nil, dbus.NewError("org.freedesktop.login1.OperationInProgress",
			[]any{"HandleNvidiaSleep=yes: the driver has not answered the last request yet"})
	}
	idle := func() { nvidiaIdle.Store(true) }
	f, err := os.OpenFile(nvidiaSuspendPath, os.O_WRONLY, 0)
	if err != nil {
		idle()
		return nil, dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
			[]any{fmt.Sprintf("HandleNvidiaSleep=yes: %v", err)})
	}
	vt := nvidiaSleepVT(nvidiaSessions(), uid)
	if vt != 0 {
		if err := nvidiaChvt(nvidiaParkVT); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: HandleNvidiaSleep: switch to VT %d: %v\n", nvidiaParkVT, err)
		}
	}
	back := func() {
		if vt != 0 {
			if err := nvidiaChvt(vt); err != nil {
				fmt.Fprintf(os.Stderr, "slinit-logind: HandleNvidiaSleep: switch back to VT %d: %v\n", vt, err)
			}
		}
	}
	word := "suspend"
	if state == "disk" || state == "hybrid" {
		word = "hibernate"
	}
	// A write that answers after the bound did put the GPU to sleep, on
	// a machine that will not sleep now: wake it, and only then close.
	lateResume := func(err error) {
		defer idle()
		if err == nil {
			err = nvidiaWriteString(f, "resume\n")
		}
		f.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: HandleNvidiaSleep: late answer from %s: %v\n", nvidiaSuspendPath, err)
		}
	}
	if timedOut, err := nvidiaWrite(f, word, lateResume); timedOut {
		back()
		return nil, dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
			[]any{fmt.Sprintf("HandleNvidiaSleep=yes: %v; not sleeping", err)})
	} else if err != nil {
		f.Close()
		idle()
		back()
		fmt.Fprintf(os.Stderr, "slinit-logind: HandleNvidiaSleep: write %q to %s: %v; sleeping anyway\n",
			word, nvidiaSuspendPath, err)
		return func() {}, nil
	}
	return func() {
		late := func(err error) {
			defer idle()
			f.Close()
			if err != nil {
				fmt.Fprintf(os.Stderr, "slinit-logind: HandleNvidiaSleep: late \"resume\": %v\n", err)
			}
		}
		timedOut, err := nvidiaWrite(f, "resume", late)
		if !timedOut {
			f.Close()
			idle()
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: HandleNvidiaSleep: write \"resume\" to %s: %v\n", nvidiaSuspendPath, err)
		}
		back()
	}, nil
}
