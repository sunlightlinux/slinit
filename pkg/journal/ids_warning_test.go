package journal

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The missing-machine-id warning is worth printing on a normal boot: it
// means the journal's host identity changes on every reboot, and
// the operator can make the file. It is not worth printing in a container,
// where images routinely ship without the file and the operator has
// nothing to act on — it was the first line of every `docker logs`.
func TestTransientIDWarningCanBeSilenced(t *testing.T) {
	var buf bytes.Buffer
	oldOut, oldOn, oldPath := warnOut, transientIDWarning, MachineIDPath
	t.Cleanup(func() {
		warnOut, transientIDWarning, MachineIDPath = oldOut, oldOn, oldPath
	})
	warnOut = &buf
	MachineIDPath = filepath.Join(t.TempDir(), "machine-id") // absent

	transientIDWarning = true
	if _, err := resolveMachineID(); err != nil {
		t.Fatalf("resolveMachineID: %v", err)
	}
	if !strings.Contains(buf.String(), "transient machine ID") {
		t.Errorf("warning missing when warnings are on; got %q", buf.String())
	}
	// It says how to make one, with a command that does. It named
	// slinit-init-maker, which does not.
	_, fix, _ := strings.Cut(strings.TrimSpace(buf.String()), "a lasting one: ")
	if out, err := exec.Command("/bin/sh", "-c", strings.TrimSuffix(fix, ")")).CombinedOutput(); fix == "" || err != nil {
		t.Fatalf("the command %q: %v: %s", fix, err, out)
	}
	buf.Reset()
	if id, err := resolveMachineID(); err != nil || len(id) != idHexLen || buf.Len() != 0 {
		t.Errorf("after the command: ID %q, %v, %q", id, err, buf.String())
	}
	os.Remove(MachineIDPath)

	buf.Reset()
	SetTransientIDWarning(false)
	if _, err := resolveMachineID(); err != nil {
		t.Fatalf("resolveMachineID: %v", err)
	}
	if buf.Len() != 0 {
		t.Errorf("warning printed after SetTransientIDWarning(false): %q", buf.String())
	}
}

// A malformed /etc/machine-id made InitIDs return before marking the
// cache initialised, and the getters panic until it is: the first
// service event then panicked PID 1, which is a kernel panic at boot.
// InitIDs still reports the problem, but the IDs are usable.
func TestInitIDsMalformedMachineIDStillInitialises(t *testing.T) {
	oldPath := MachineIDPath
	resetIDsForTest()
	t.Cleanup(func() {
		MachineIDPath = oldPath
		resetIDsForTest()
	})
	MachineIDPath = filepath.Join(t.TempDir(), "machine-id")
	if err := os.WriteFile(MachineIDPath, []byte("this is not a machine id\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := InitIDs("h"); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Errorf("InitIDs: err = %v, want the malformed machine-id reported", err)
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("getter panicked after InitIDs reported an error: %v", r)
			}
		}()
		if m := MachineID(); !isValidID(m) {
			t.Errorf("MachineID = %q, want a valid transient ID", m)
		}
		if b := BootID(); !isValidID(b) {
			t.Errorf("BootID = %q, want a valid ID", b)
		}
		if h := Hostname(); h != "h" {
			t.Errorf("Hostname = %q, want h", h)
		}
	}()
}

// An empty /etc/machine-id, or one holding "uninitialized", is how
// images ship one to be filled on first boot; systemd treats both as a
// missing file. Reported as malformed, they brought back the warning a
// container is meant to be spared on every start.
func TestUnsetMachineIDIsLikeMissing(t *testing.T) {
	var buf bytes.Buffer
	oldOut, oldOn, oldPath := warnOut, transientIDWarning, MachineIDPath
	t.Cleanup(func() {
		warnOut, transientIDWarning, MachineIDPath = oldOut, oldOn, oldPath
	})
	warnOut = &buf
	SetTransientIDWarning(false)
	MachineIDPath = filepath.Join(t.TempDir(), "machine-id")
	for _, content := range []string{"", "\n", "uninitialized\n"} {
		if err := os.WriteFile(MachineIDPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		id, err := resolveMachineID()
		if err != nil || !isValidID(id) {
			t.Errorf("machine-id %q: %q, %v; want a transient ID and no error", content, id, err)
		}
	}
	if buf.Len() != 0 {
		t.Errorf("warned with warnings silenced: %q", buf.String())
	}
}
