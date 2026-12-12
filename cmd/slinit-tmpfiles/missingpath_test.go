package main

import (
	"path/filepath"
	"testing"
)

// TestAdjustMissingPathIsNoOp: systemd-tmpfiles runs the adjusting types
// (w e z Z a A h H t T k K) through glob_item, and a path that does not
// exist, or whose parent does not, matches nothing and is no error.
// slinit-tmpfiles failed z /dev/kvm, Z /run/log/journal/%m, a
// /run/tpm2-tss/eventlog and the like on a machine without them and
// exited 1 at every boot.
func TestAdjustMissingPathIsNoOp(t *testing.T) {
	dir := t.TempDir()
	args := map[string]string{
		"a": "u:root:r", "A": "u:root:r", "h": "+i", "H": "+i",
		"t": "user.x=1", "T": "user.x=1", "k": "cap_net_raw+ep", "K": "cap_net_raw+ep",
		"w": "1",
	}
	for _, kind := range []string{"w", "e", "z", "Z", "a", "A", "h", "H", "t", "T", "k", "K"} {
		for _, p := range []string{
			filepath.Join(dir, "missing"),
			filepath.Join(dir, "nodir", "missing"),
		} {
			line := kind + " " + p + " 0640 - - - " + args[kind]
			e, err := parseLine(line)
			if err != nil {
				t.Fatalf("parse %q: %v", line, err)
			}
			if err := apply(e); err != nil {
				t.Errorf("%s on %s: %v, want no error, as systemd-tmpfiles", kind, p, err)
			}
		}
	}
}
