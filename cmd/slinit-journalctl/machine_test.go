package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/machine"
)

// -M must refuse an entry whose PID now belongs to another process: the
// launcher was SIGKILLed, its entry stayed, and the PID was reused by a
// host process, whose /proc/PID/root is the host's root. Here the PID
// is this test's own, a host process.
func TestMachineReusedPIDRefused(t *testing.T) {
	dir := t.TempDir()
	prev := machine.Dir()
	machine.SetDir(dir)
	defer machine.SetDir(prev)

	self := strconv.Itoa(os.Getpid())
	// A different start time.
	os.WriteFile(filepath.Join(dir, "web"), []byte(self+"\nSTARTTIME=1\n"), 0o644)

	err := runQuery(options{machineTarget: "web", quiet: true})
	if err == nil || !strings.Contains(err.Error(), "another process") {
		t.Errorf("-M web on a reused PID: err = %v, want a refusal", err)
	}
}

// An entry written by an older slinit records no start time. Its live
// PID is used as that slinit used it, whenever the entry was written:
// judging it by the file's mtime against a boot time that moves with
// wall-clock steps refused running containers after an NTP sync.
func TestLookupMachineAcceptsLegacy(t *testing.T) {
	dir := t.TempDir()
	prev := machine.Dir()
	machine.SetDir(dir)
	defer machine.SetDir(prev)

	legacy := filepath.Join(dir, "old")
	os.WriteFile(legacy, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644)
	past := time.Now().Add(-24 * time.Hour)
	os.Chtimes(legacy, past, past)
	if _, err := lookupMachine("old"); err != nil {
		t.Errorf("lookupMachine(legacy entry, live PID) = %v", err)
	}
}

func TestLookupMachineAccepts(t *testing.T) {
	dir := t.TempDir()
	prev := machine.Dir()
	machine.SetDir(dir)
	defer machine.SetDir(prev)

	if err := machine.Register(machine.Machine{Name: "self", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	if _, err := lookupMachine("self"); err != nil {
		t.Errorf("lookupMachine(registered live process) = %v", err)
	}
	if _, err := lookupMachine("nope"); err == nil || !strings.Contains(err.Error(), "no such machine") {
		t.Errorf("lookupMachine(unknown) = %v", err)
	}
}

// The kernel takes connections for a container whose init is stopped, and
// no reply ever comes: -M waited for ever.
func TestMachineInitThatDoesNotAnswer(t *testing.T) {
	defer func(d time.Duration) { machineAnswerTimeout = d }(machineAnswerTimeout)
	machineAnswerTimeout = 50 * time.Millisecond
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock) // nothing accepts
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	done := make(chan error, 1)
	go func() {
		_, err := selectEvents(options{machineTarget: "web", socketPath: sock})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "-M web: the container's init did not answer") {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("still waiting")
	}
}

// Once the init has answered there is no time limit: the next entry a
// --follow waits for may be long in coming.
func TestMachineNoLimitAfterTheAnswer(t *testing.T) {
	defer func(d time.Duration) { machineAnswerTimeout = d }(machineAnswerTimeout)
	machineAnswerTimeout = 2 * time.Second
	sock := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	limit := time.Now().Add(machineAnswerTimeout + 200*time.Millisecond)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		control.ReadPacket(c)
		control.WritePacket(c, control.RplyCPVersion, []byte{1, 0, 1, 0})
		control.ReadPacket(c)
		time.Sleep(time.Until(limit)) // the time limit itself is under test
		control.WritePacket(c, control.RplyJournalDone, nil)
	}()
	conn, err := dialControl(options{machineTarget: "web"}, sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := control.WritePacket(conn, control.CmdJournalQuery, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := collectStream(conn); err != nil {
		t.Error(err)
	}
}

// A machine registered with ROOT=/ had this host's journal files verified
// under its name.
func TestMachineRegisteredRootIsTheHosts(t *testing.T) {
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink("/", link); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"/", link} {
		_, err := machineJournalFiles(&machine.Machine{Name: "web", PID: os.Getpid(), Root: root})
		if err == nil || !strings.Contains(err.Error(), "its root is this host's") {
			t.Errorf("ROOT=%s: %v, want a refusal", root, err)
		}
	}
}

// A query of a machine whose roots are this host's showed the host's
// journal under the machine's name.
func TestMachineQueryOfHostRoot(t *testing.T) {
	dir := t.TempDir()
	prev := machine.Dir()
	machine.SetDir(dir)
	defer machine.SetDir(prev)
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink("/", link); err != nil {
		t.Fatal(err)
	}

	for _, root := range []string{"", "/", link} {
		if err := machine.Register(machine.Machine{Name: "web", PID: os.Getpid(), Root: root}); err != nil {
			t.Fatal(err)
		}
		_, err := captureStdout(t, func() error { return runQuery(options{machineTarget: "web", quiet: true}) })
		if err == nil || !strings.Contains(err.Error(), "-M web: its root is this host's") {
			t.Errorf("ROOT=%q: %v, want a refusal", root, err)
		}
	}

	// A root of its own is still read, though the process is the host's.
	if err := machine.Register(machine.Machine{Name: "web", PID: os.Getpid(), Root: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	err := runQuery(options{machineTarget: "web", quiet: true})
	if err == nil || !strings.Contains(err.Error(), "no persistent journal files") {
		t.Errorf("own root without a journal: %v", err)
	}
}
