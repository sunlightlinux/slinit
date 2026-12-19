package recovery

import (
	"errors"
	"os"
	"sync/atomic"
)

// PasswordlessShellOption is the kernel command line word that allows a
// root shell without a password where sulogin is missing.
const PasswordlessShellOption = "slinit.passwordless-shell"

// ErrNoSulogin is FindShell's answer where nothing can ask for the root
// password.
var ErrNoSulogin = errors.New("no sulogin to ask for the root password (" +
	PasswordlessShellOption + " on the kernel command line allows a shell without one)")

// The shells, variables so that a test can stand in others. sulogin asks
// for the root password: a console within reach does not make a trusted
// user.
//
// bash sits before sh because on serial consoles busybox ash's line
// editor sends `ESC[6n` cursor-position queries at every prompt,
// whatever TERM says, and the emulator's reply lands on the shell's
// stdin as a stray `[...` command. bash's readline honors TERM=dumb
// (which slinit sets in the child env) and sends none.
var (
	suloginCandidates = []string{"/sbin/sulogin", "/bin/sulogin", "/usr/sbin/sulogin", "/usr/bin/sulogin"}
	shellCandidates   = []string{"/bin/bash", "/usr/bin/bash", "/bin/sh", "/usr/bin/sh"}
)

var passwordlessShell atomic.Bool

// AllowPasswordlessShell lets FindShell fall back to a plain shell.
func AllowPasswordlessShell(allow bool) { passwordlessShell.Store(allow) }

// FindShell returns the program for a root shell on a console that slinit
// opens itself: the boot menus, rescue and emergency mode, the debug
// shell, the crash shell and a failed switch-root. It is sulogin. A plain
// shell takes its place only where sulogin is missing and the kernel
// command line allows it.
func FindShell() (string, error) {
	if p := firstPresent(suloginCandidates); p != "" {
		return p, nil
	}
	if !passwordlessShell.Load() {
		return "", ErrNoSulogin
	}
	if p := firstPresent(shellCandidates); p != "" {
		return p, nil
	}
	return "", errors.New("no sulogin, bash or sh found")
}

func firstPresent(paths []string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}
