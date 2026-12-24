// slinit-coredump — the kernel's core_pattern helper, after
// systemd-coredump.
//
// The kernel runs it as root for every process that dumps core, with the
// core on standard input and the crash described by the arguments:
//
//	kernel.core_pattern=|/usr/bin/slinit-coredump %P %u %g %s %t %c %h %d %F
//
// It records the crash (a JSON record and one syslog line), stores the
// core gzip-compressed under /var/lib/systemd/coredump as
// core.COMM.UID.BOOTID.PID.USEC.gz, and keeps that directory within its
// limits. slinit-coredumpctl reads what it leaves.
//
// It runs as root on input the crashing process controls — its name, its
// executable path, its core — so it writes only into a root-owned
// directory through one descriptor, never follows a link, bounds every
// read, escapes the name before it reaches a file name or a log line,
// and runs nothing.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/coredump"
)

var version = "dev"

// Variables so tests can redirect them.
var (
	logSocket  = "/dev/log"
	kmsgPath   = "/dev/kmsg"
	now        = time.Now
	runTimeout = 10 * time.Minute
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-coredump %s\n", version)
		return
	}
	if len(os.Args) == 2 && (os.Args[1] == "--help" || os.Args[1] == "-h") {
		fmt.Println("Usage: slinit-coredump PID UID GID SIGNAL TIMESTAMP RLIMIT HOSTNAME [DUMPABLE [PIDFD]]")
		fmt.Println("Run by the kernel through kernel.core_pattern; see slinit-coredump(8).")
		return
	}
	// The kernel starts helpers with umask 0; files get explicit modes,
	// but the directories made on the way must not be world-writable.
	unix.Umask(0o022)

	// A stuck pipe or a slow disk must not leave helpers piling up, each
	// holding a dying process: past the deadline the core read fails,
	// and a little later the process exits whatever it is doing.
	backstop := time.AfterFunc(runTimeout+30*time.Second, func() {
		logLine(prioErr, "timed out, giving up")
		os.Exit(1)
	})
	defer backstop.Stop()

	stdin := os.Stdin
	if unix.SetNonblock(0, true) == nil {
		stdin = os.NewFile(0, "stdin") // pollable, so a deadline applies
	}
	if err := run(os.Args[1:], stdin); err != nil {
		logLine(prioErr, err.Error())
		os.Exit(1)
	}
}

// run handles one crash.
func run(args []string, stdin *os.File) error {
	deadline := now().Add(runTimeout)
	a, err := parseArgs(args)
	if err != nil {
		return err
	}
	cfg := loadConfig()
	for _, w := range cfg.Warnings {
		logLine(prioWarning, w)
	}
	// Metadata first: /proc/PID describes the process only until the
	// kernel is done with it.
	p, trusted, err := readProc(a)
	if err != nil {
		logLine(prioWarning, err.Error())
	}
	grant := trusted && userMayRead(a, p)

	rec := coredump.Record{
		MessageID:  coredump.MessageID,
		PID:        a.PID,
		UID:        a.UID,
		GID:        a.GID,
		Signal:     a.Signal,
		SignalName: unix.SignalName(unix.Signal(a.Signal)),
		Timestamp:  a.Timestamp * 1000000,
		RLimit:     a.RLimit,
		Hostname:   coredump.Escape(bound(a.Hostname, 256)),
		Comm:       coredump.Escape(p.Comm),
		Exe:        coredump.Escape(p.Exe),
		Cmdline:    coredump.Escape(p.Cmdline),
		Cgroup:     coredump.Escape(p.Cgroup),
		Cwd:        coredump.Escape(p.Cwd),
		Root:       coredump.Escape(p.Root),
		BootID:     bootID(),
	}
	stem := coreName(p.Comm, a.UID, rec.BootID, a.PID, rec.Timestamp)

	dirfd, err := openStorage(storageDir)
	if err != nil {
		// Nowhere to keep anything; the log line is all there is.
		rec.NotStored = err.Error()
		logLine(prioCrit, message(&rec))
		return nil
	}
	defer unix.Close(dirfd)

	var stored string
	switch {
	case cfg.Storage == "none":
		rec.NotStored = "Storage=none"
	case a.RLimit < uint64(os.Getpagesize()):
		rec.NotStored = fmt.Sprintf("RLIMIT_CORE is %d", a.RLimit)
	case max(cfg.ProcessSizeMax, cfg.ExternalSizeMax) == 0:
		rec.NotStored = "ProcessSizeMax= and ExternalSizeMax= are 0"
	default:
		// Old cores go first, as in systemd: a disk already below
		// KeepFree= must not cost this crash its core.
		if _, err := vacuum(dirfd, "", cfg); err != nil {
			logLine(prioWarning, "vacuum: "+err.Error())
		}
		_ = stdin.SetReadDeadline(deadline)
		stored, err = storeCore(dirfd, stdin, stem, a, cfg, grant, &rec)
		if err != nil {
			rec.NotStored = err.Error()
		}
	}
	removed, err := vacuum(dirfd, stored, cfg)
	if err != nil {
		logLine(prioWarning, "vacuum: "+err.Error())
	}
	switch {
	case removed:
		rec.Truncated, rec.Size = false, 0
		rec.NotStored = "removed to stay within MaxUse= and KeepFree=: it alone exceeded them, or its user's cores take the most space"
	case stored != "":
		rec.Filename = storageDir + "/" + stored
	}
	rec.Message = message(&rec)
	if err := writeRecord(dirfd, stem+coredump.RecordSuffix, &rec, a.UID, grant); err != nil {
		logLine(prioWarning, "record: "+err.Error())
	}
	logLine(prioCrit, rec.Message)
	return nil
}

// storeCore writes the core and returns its file name, or "" with the
// reason when it was not kept.
func storeCore(dirfd int, in *os.File, stem string, a crashArgs, cfg coreConfig, grant bool, rec *coredump.Record) (string, error) {
	f, tmp, err := createTemp(dirfd)
	if err != nil {
		return "", err
	}
	defer f.Close()
	limit := min(a.RLimit, max(cfg.ProcessSizeMax, cfg.ExternalSizeMax))
	fsSize, _, err := fsStat(dirfd)
	if err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return "", err
	}
	maxUse, keepFree := limits(cfg, fsSize)
	w, err := newSpaceWriter(f, func() (uint64, error) {
		_, free, err := fsStat(dirfd)
		if err != nil {
			return 0, err
		}
		stored, err := storedCores(dirfd)
		if err != nil {
			return 0, err
		}
		return writeBudget(free, stored, keepFree), nil
	}, maxUse)
	if err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return "", err
	}
	res, err := writeCore(w, in, limit, cfg.ExternalSizeMax)
	if err == nil && res.TooLarge {
		err = fmt.Errorf("core is larger than ExternalSizeMax=%d", cfg.ExternalSizeMax)
	}
	if err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return "", err
	}
	rec.Truncated, rec.Size = res.Truncated, res.Size
	final := stem + coredump.CompressSuffix
	if err := publish(dirfd, f, tmp, final, a.UID, grant); err != nil {
		if errors.Is(err, errACL) {
			logLine(prioWarning, err.Error())
			return final, nil
		}
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return "", err
	}
	return final, nil
}

// writeRecord stores the record with the same access as the core: it
// names the process's command line and working directory, which are the
// user's to see only when the core is.
func writeRecord(dirfd int, name string, rec *coredump.Record, uid uint32, grant bool) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	f, tmp, err := createTemp(dirfd)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return err
	}
	if err := publish(dirfd, f, tmp, name, uid, grant); err != nil && !errors.Is(err, errACL) {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return err
	}
	return nil
}

// message is the log line, in systemd's words where it has them. The process
// is named as in the core's file name.
func message(r *coredump.Record) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Process %d (%s) of user %d", r.PID, escapeComm(coredump.Unescape(r.Comm)), r.UID)
	if r.NotStored == "" {
		b.WriteString(" dumped core.")
	} else {
		fmt.Fprintf(&b, " terminated abnormally with signal %d/%s; core not stored: %s.",
			r.Signal, strings.TrimPrefix(r.SignalName, "SIG"), r.NotStored)
	}
	if r.Truncated {
		b.WriteString(" The core was truncated.")
	}
	return b.String()
}

func bootID() string {
	b, err := readBounded(procRoot+"/sys/kernel/random/boot_id", 64)
	if err != nil {
		return "unknown"
	}
	id := strings.ReplaceAll(strings.TrimSpace(string(b)), "-", "")
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "unknown"
		}
	}
	return id
}

func bound(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

const (
	prioCrit    = 2
	prioErr     = 3
	prioWarning = 4
)

// logLine sends one message to the system log. slinit's journal takes
// external messages only through the syslog socket, which carries no
// structured fields; the fields systemd attaches to its message are in
// the record instead. With no syslog socket the line goes to the kernel
// log, so a crash is not lost from both.
func logLine(prio int, msg string) {
	msg = strings.ReplaceAll(msg, "\n", " ")
	ident := fmt.Sprintf("slinit-coredump[%d]", os.Getpid())
	if c, err := net.DialTimeout("unixgram", logSocket, time.Second); err == nil {
		_ = c.SetWriteDeadline(time.Now().Add(time.Second))
		_, err = fmt.Fprintf(c, "<%d>%s: %s", 3<<3|prio, ident, msg)
		c.Close()
		if err == nil {
			return
		}
	}
	if f, err := os.OpenFile(kmsgPath, os.O_WRONLY|unix.O_NOFOLLOW, 0); err == nil {
		fmt.Fprintf(f, "<%d>%s: %s\n", prio, ident, msg)
		f.Close()
	}
}
