package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// SIGTERM during the backlog replay is a clean shutdown: it ended the
// daemon on the spot, and what had arrived was not on disk.
func TestStopDuringReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "slinit-journald")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building: %v\n%s", err, out)
	}
	// A slinit that sends one event and then nothing.
	sockDir, err := os.MkdirTemp("/tmp", "jd")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	ln, err := net.Listen("unix", filepath.Join(sockDir, "c"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	sent := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			sent <- err
			return
		}
		defer conn.Close()
		if _, _, err = control.ReadPacket(conn); err == nil {
			var body []byte
			if body, err = json.Marshal(ev(100, "arrived-in-time")); err == nil {
				err = control.WritePacket(conn, control.RplyJournalEntry, body)
			}
		}
		sent <- err
		conn.Read(make([]byte, 1)) // until the daemon hangs up
	}()

	j := filepath.Join(dir, "j")
	var out bytes.Buffer
	// With a namespace it leaves /run alone.
	cmd := exec.Command(bin, "--dir="+j, "--volatile-dir=", "--format=jsonl", "--namespace=test",
		"--control-socket="+ln.Addr().String(), "--socket="+filepath.Join(sockDir, "e"), "--pid-file=", "--admin-socket=")
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-sent:
		if err != nil {
			t.Errorf("setup: %v", err)
		}
	case err := <-exited:
		t.Fatalf("it ended before the replay: %v\n%s", err, &out)
	}
	cmd.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("exit: %v, want a clean shutdown\n%s", err, &out)
		}
	case <-time.After(20 * time.Second):
		cmd.Process.Kill()
		<-exited
		t.Fatalf("still replaying after SIGTERM\n%s", &out)
	}
	files, _ := filepath.Glob(filepath.Join(j, "*"))
	for _, f := range files {
		if b, _ := os.ReadFile(f); bytes.Contains(b, []byte("arrived-in-time")) {
			return
		}
	}
	t.Errorf("what had arrived is not in the journal (%v)\n%s", files, &out)
}
