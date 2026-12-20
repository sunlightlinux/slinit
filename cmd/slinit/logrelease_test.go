package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/logging"
)

// The catch-all log in its default place, on /run's tmpfs, is not let go
// of at shutdown: /run stays mounted. Anything on the root file system
// is.
func TestOnKeptRun(t *testing.T) {
	var run, root unix.Stat_t
	if unix.Stat("/run", &run) != nil || unix.Stat("/", &root) != nil || run.Dev == root.Dev {
		t.Skip("/run is not a file system of its own here")
	}
	if !onKeptRun(uint64(run.Dev)) {
		t.Error("a file on /run's file system would be released")
	}
	if onKeptRun(uint64(root.Dev)) {
		t.Error("a file on the root file system would be kept open")
	}
}

// Once the log file is let go of, the log goes to the console. After a
// failed exec there is no catch-all logger in between, and a line to a
// console that had stopped did not return, with nothing unmounted.
func TestReleasedLogFileAndAStoppedConsole(t *testing.T) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pty here: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	tty, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tty.Close()
	if err := unix.IoctlSetInt(int(tty.Fd()), unix.TCXONC, unix.TCOOFF); err != nil {
		t.Fatal(err)
	}
	stderr, err := unix.FcntlInt(2, unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		t.Fatal(err)
	}
	restore := func() { _ = util.Dup2(stderr, 2); _ = unix.Close(stderr) }
	if err := util.Dup2(int(tty.Fd()), 2); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "log")
	lf, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	logger := logging.New(logging.LevelInfo)
	logger.SetOutput(lf)
	done := make(chan struct{})
	go func() {
		defer close(done)
		logger.Info("before")
		releaseLogFiles(logger, lf, false, nil)
		logger.Info("after")
	}()
	var stuck bool
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		stuck = true
	}
	master.Close() // ends a write still waiting on the terminal
	<-done
	restore()
	if stuck {
		t.Error("a line to the stopped console does not return")
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "before") || strings.Contains(string(b), "after") {
		t.Errorf("the log file has %q", b)
	}
}
