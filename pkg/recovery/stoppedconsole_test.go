package recovery

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// stoppedPty is a pty whose output is stopped: a VT after Ctrl-S or
// Scroll Lock, a serial line held off by XOFF.
func stoppedPty(t *testing.T) (path string) {
	t.Helper()
	_, path, _ = ptyPair(t)
	ctl, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetInt(int(ctl.Fd()), unix.TCXONC, unix.TCOOFF); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Lets a writer a failed test left behind go.
		_ = unix.IoctlSetInt(int(ctl.Fd()), unix.TCXONC, unix.TCOON)
		ctl.Close()
	})
	return path
}

// The boot-failure menus reboot by themselves when nobody answers. On a
// console that had stopped, PID 1 was held in the middle of writing the
// menu, and the machine stayed there.
func TestMenusTimeOutOnAStoppedConsole(t *testing.T) {
	for name, present := range map[string]func(path string) string{
		"load failure": func(path string) string {
			return Present(Options{ConsolePath: path, Timeout: time.Second}).String()
		},
		"collapse": func(path string) string {
			return PresentCollapse(CollapseOptions{ConsolePath: path, Timeout: time.Second}).String()
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := stoppedPty(t)
			got := make(chan string, 1)
			go func() { got <- present(path) }()
			select {
			case a := <-got:
				if a != "timeout(reboot)" {
					t.Errorf("the menu ended with %s", a)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the menu is still being written; the automatic reboot never comes")
			}
		})
	}
}

// Stop waits for an open menu to time out, so one held up in a write
// held up what calls Stop: PID 1 on its way to the boot-failure menu.
func TestDebuggerStopsOnAStoppedConsole(t *testing.T) {
	master, path, _ := ptyPair(t)
	ctl, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.Close()
	paused := make(chan struct{})
	d := NewDebugger(DebuggerOptions{
		ConsolePath:        path,
		Timeout:            time.Second,
		StatusFn:           func() StatusSnapshot { return StatusSnapshot{} },
		PauseBootConsoleFn: func() { close(paused) },
	})
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetInt(int(ctl.Fd()), unix.TCXONC, unix.TCOOFF); err != nil {
		t.Fatal(err)
	}
	defer unix.IoctlSetInt(int(ctl.Fd()), unix.TCXONC, unix.TCOON)
	if _, err := fmt.Fprint(master, "\x02"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-paused:
	case <-time.After(10 * time.Second):
		t.Fatal("Ctrl-B did not open the menu")
	}
	stopped := make(chan struct{})
	go func() { d.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(15 * time.Second):
		t.Fatal("Stop waits for a menu that cannot be written")
	}
}
