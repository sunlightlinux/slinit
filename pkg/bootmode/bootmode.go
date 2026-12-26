// Package bootmode parses the kernel command line for slinit boot-time
// operator selectors (emergency / rescue / debug-shell / confirm-spawn /
// crash-shell / log-level). Centralises what was previously scattered
// kcmdlineHasFlag calls in cmd/slinit/main.go and lays the ground for
// systemd-parity operator features (Phases 2-5 of the recovery+boot
// refactor).
//
// Naming aligns with systemd's kernel-cmdline vocabulary
// (systemd.debug-shell, systemd.confirm_spawn, systemd.crash_shell,
// systemd.log_level) except the vendor prefix is slinit.* and the
// hyphen/underscore convention is normalised to hyphens throughout —
// matching the rest of slinit's cmdline surface (slinit.debug,
// slinit.rescue, slinit.emergency all pre-existed).
package bootmode

import (
	"os"
	"strconv"
	"strings"
)

// Mode is the target boot mode: which service graph slinit activates
// after PID-1 initialisation. Emergency and Rescue skip the normal boot
// entirely and drop to sulogin, mirroring systemd's emergency.target /
// rescue.target semantics. The distinction between them is that Rescue
// mounts local filesystems first — Emergency does not, so it works even
// when the root FS mount is broken.
type Mode int

const (
	// Normal boot uses the configured boot service (default "boot",
	// overridable via -t / positional args). No emergency handling.
	Normal Mode = iota
	// Emergency boot: minimal path — sulogin on /dev/console, no
	// filesystems, no services. Escape hatch when root FS is corrupt
	// or a critical service is broken so early that even Rescue
	// cannot come up.
	Emergency
	// Rescue boot: like Emergency but with local filesystems mounted
	// so the operator can run fsck, edit /etc, etc. Sysvinit runlevel
	// 1 / "single" map here (dinit and sysvinit both treat "single"
	// as roughly the same thing).
	Rescue
)

// String returns the lowercase name of the mode, suitable for logging.
// Unknown Mode values fall back to "normal" — no reason to advertise
// an internal enum mismatch to the operator.
func (m Mode) String() string {
	switch m {
	case Emergency:
		return "emergency"
	case Rescue:
		return "rescue"
	default:
		return "normal"
	}
}

// Options captures every slinit-relevant setting parsed from the kernel
// command line. Zero values mean "no override requested" — main.go
// interprets them as "use flag/env default".
type Options struct {
	// Mode is the target boot mode. Emergency and Rescue skip the
	// normal service graph entirely.
	Mode Mode
	// DebugShell requests a persistent sulogin on a secondary VT
	// (default /dev/tty9), analog of systemd.debug-shell. Independent
	// of Mode — a Normal boot can still enable debug-shell for
	// post-boot access without pressing Ctrl-B at the right moment.
	DebugShell bool
	// ConfirmSpawn asks [y/n/skip] before each service is brought up
	// (systemd.confirm_spawn=yes). Slows boot dramatically — for
	// debugging service-order issues.
	ConfirmSpawn bool
	// CrashShell drops to sulogin instead of exiting on PID-1 panic
	// (systemd.crash_shell=1). Without it, PID-1 crash → kernel
	// panic (or reboot, depending on kernel policy).
	CrashShell bool
	// PasswordlessShell lets the shells slinit opens itself (rescue,
	// emergency, debug and crash shell, the boot menus) be a plain
	// root shell where sulogin is missing. Without it there is none.
	PasswordlessShell bool
	// LogLevel overrides slinit's console log level when non-empty
	// (analog systemd.log_level=). One of debug / info / notice /
	// warn / error / critical / none — validated by the logger, not
	// here.
	LogLevel string
	// Debug is the legacy slinit.debug flag — verbose console
	// logging. Equivalent to LogLevel="debug" but kept separate so
	// existing operators' muscle memory keeps working.
	Debug bool
	// RebootWatchdog arms /dev/watchdog with a short timeout on
	// ShutdownReboot instead of relying on the kernel's reboot(2)
	// syscall alone. Useful on embedded boards whose SoC reboot is
	// unreliable (partial GPIO state, bootrom quirks) but whose WDT
	// peripheral always produces a clean hardware reset. finit-parity
	// (`reboot-watchdog = true` in Finit's global config).
	RebootWatchdog bool
	// Quiet suppresses slinit's [OK]/[FAIL] boot-console cascade so
	// a graphical splash (Plymouth) can hold the framebuffer
	// undisturbed. Triggered by either `splash` (the standard
	// Linux/Plymouth boot marker — user asked for a cinematic
	// boot) or `slinit.quiet` (explicit override, in case splash
	// is off but the operator wants a silent boot anyway). Applied
	// to the logger by forcing quietMode = true, which flips
	// bootConsole off and bumps the console-level to Error.
	Quiet bool

	// RebootDelaySec is finit-parity for `reboot-delay = N`: a
	// pause (in seconds) between the shutdown-hook and the reboot
	// syscall. Zero = disabled. Clamped downstream to [0, 60] to
	// prevent a runaway config from wedging shutdown.
	RebootDelaySec uint32

	// FirstBoot is systemd.condition_first_boot=, "yes" or "no": what
	// condition-first-boot is told instead of what /etc/machine-id says.
	FirstBoot string
}

// Parse extracts slinit boot-mode settings from a raw kernel cmdline
// string (whitespace-separated tokens). Handles both bare tokens and
// KEY=VALUE forms; unknown tokens are silently ignored (the kernel
// forwards many of its own args through to PID 1). Last-mode-wins for
// conflicts: `emergency rescue` yields Rescue, matching systemd's
// precedence — the operator's most-recently-typed intent wins.
//
// Recognized tokens:
//
//	Bare:
//	  single, s, 1           — Mode = Rescue (sysvinit runlevel 1 compat)
//	  emergency              — Mode = Emergency
//	  rescue                 — Mode = Rescue
//	  splash                 — Quiet = true (plymouth marker; silence [OK] cascade)
//	  slinit.emergency       — Mode = Emergency
//	  slinit.rescue          — Mode = Rescue
//	  slinit.quiet           — Quiet = true (explicit, no-plymouth path)
//	  slinit.debug-shell     — DebugShell = true
//	  slinit.confirm-spawn   — ConfirmSpawn = true
//	  slinit.crash-shell     — CrashShell = true
//	  slinit.passwordless-shell — PasswordlessShell = true
//	  slinit.debug           — Debug = true (verbose logging, legacy)
//	  slinit.reboot-watchdog — RebootWatchdog = true (WDT-driven reset)
//	Key=value:
//	  slinit.log-level=<lvl>   — LogLevel = <lvl>
//	  slinit.reboot-delay=<N>  — RebootDelaySec = <N> (pre-reboot pause)
//	  systemd.condition_first_boot=<bool> — FirstBoot (bare: yes; '-' does for '_')
func Parse(cmdline string) Options {
	var opts Options
	for _, tok := range fields(cmdline) {
		key, value, hasValue := tok, "", false
		if i := strings.IndexByte(tok, '='); i >= 0 {
			key = tok[:i]
			value = tok[i+1:]
			hasValue = true
		}
		// Bare-token selectors — any KEY=VALUE form is treated as
		// something else (kernel arg like root=/dev/sda1) and skipped
		// so a `single=1` misparse can't accidentally trip Rescue.
		if !hasValue {
			switch key {
			case "single", "s", "1":
				opts.Mode = Rescue
				continue
			case "emergency":
				opts.Mode = Emergency
				continue
			case "rescue":
				opts.Mode = Rescue
				continue
			case "splash":
				// Standard Linux/Plymouth marker — user asked for
				// a cinematic boot. Silence slinit's [OK] cascade
				// so it does not overwrite the splash framebuffer
				// via text-mode /dev/console writes.
				opts.Quiet = true
				continue
			case "slinit.quiet":
				// Explicit slinit.quiet — for operators who want
				// a silent boot without plymouth. Independent of
				// splash so either alone suffices.
				opts.Quiet = true
				continue
			}
		}
		if strings.ReplaceAll(key, "_", "-") == "systemd.condition-first-boot" {
			switch strings.ToLower(strings.Trim(value, `"`)) {
			case "1", "yes", "y", "true", "t", "on":
				opts.FirstBoot = "yes"
			case "0", "no", "n", "false", "f", "off":
				opts.FirstBoot = "no"
			case "":
				if !hasValue {
					opts.FirstBoot = "yes"
				}
			}
			continue
		}
		switch key {
		case "slinit.emergency":
			opts.Mode = Emergency
		case "slinit.rescue":
			opts.Mode = Rescue
		case "slinit.debug-shell":
			opts.DebugShell = true
		case "slinit.confirm-spawn":
			opts.ConfirmSpawn = true
		case "slinit.crash-shell":
			opts.CrashShell = true
		case "slinit.passwordless-shell":
			opts.PasswordlessShell = true
		case "slinit.debug":
			opts.Debug = true
		case "slinit.reboot-watchdog":
			opts.RebootWatchdog = true
		case "slinit.log-level":
			if hasValue {
				opts.LogLevel = value
			}
		case "slinit.reboot-delay":
			if hasValue {
				if n, err := strconv.ParseUint(value, 10, 32); err == nil {
					opts.RebootDelaySec = uint32(n)
				}
			}
		}
	}
	return opts
}

// fields splits a command line as the kernel does (next_arg in
// lib/cmdline.c): at white space outside double quotes. A quoted value
// with spaces, as in foo="a single b", is one token, so the words in it
// are never taken for selectors of their own.
func fields(cmdline string) []string {
	var out []string
	start, inQuote := -1, false
	for i := 0; i < len(cmdline); i++ {
		c := cmdline[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f' {
			if inQuote {
				continue
			}
			if start >= 0 {
				out = append(out, cmdline[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
		if c == '"' {
			inQuote = !inQuote
		}
	}
	if start >= 0 {
		out = append(out, cmdline[start:])
	}
	return out
}

// ParseFromProc reads /proc/cmdline and calls Parse. Returns zero-value
// Options + the read error on failure — callers typically log-and-continue
// (a missing /proc/cmdline means boot proceeds in Normal mode, which is
// the safe default).
func ParseFromProc() (Options, error) {
	data, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return Options{}, err
	}
	return Parse(string(data)), nil
}
