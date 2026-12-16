package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A logger stopped before its supervisor ever ran must still be waited
// for: it stayed a zombie, and its pidfd open.
func TestLoggerStoppedBeforeSupervised(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ls := &loggerSupervisor{
		label: "output-logger", svcName: "svc", argv: []string{"/bin/cat"},
		readEnd: r, logger: &testLogger{}, running: func() bool { return false },
		done: make(chan struct{}),
	}
	if ls.cmd, err = ls.spawn(); err != nil {
		t.Fatal(err)
	}
	cmd := ls.cmd
	ls.Stop()
	ls.supervise(cmd)
	if cmd.ProcessState == nil {
		cmd.Process.Wait()
		t.Error("the logger was not waited for")
	}
}

// A logger that could not be started for a while comes back by itself;
// until then the service does not block on its pipe.
func TestLoggerComesBackAfterTheLimit(t *testing.T) {
	swapVar(t, &loggerRestartDelay, time.Millisecond)
	swapVar(t, &loggerRetryInterval, 20*time.Millisecond)
	dir := t.TempDir()
	cmd, got := filepath.Join(dir, "logger"), filepath.Join(dir, "got")
	// The first one removes itself and exits: nothing to start again.
	writeExec(t, cmd, "#!/bin/sh\nrm "+cmd+"\n")
	log := &recordingLogger{}
	w, ls, err := startLoggerSupervisor([]string{cmd}, "svc", "output-logger", log,
		func() bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		w.Close()
		ls.Stop()
		<-ls.done
	}()
	waitUntil(t, "the limit", func() bool { return log.count("DISCARDING") == 1 })
	w.SetWriteDeadline(time.Now().Add(20 * time.Second))
	if _, err := w.Write(make([]byte, 1<<20)); err != nil {
		t.Fatalf("writing with the logger gone: %v", err)
	}

	// Renamed into place, so that it is never run half written.
	writeExec(t, cmd+".new", "#!/bin/sh\nexec cat >> "+got+"\n")
	if err := os.Rename(cmd+".new", cmd); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the logger to run again", func() bool { return log.count("is running again") == 1 })
	if _, err := w.Write([]byte("back\n")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the line to reach it", func() bool {
		b, _ := os.ReadFile(got)
		return strings.HasSuffix(string(b), "back\n")
	})
	if n := log.count("DISCARDING"); n != 1 {
		t.Errorf("the failure was logged %d times, want once", n)
	}
}
