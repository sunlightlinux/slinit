package service

import (
	"os"
	"path/filepath"
	"testing"
)

// A first boot is one until it is over: the service that writes the
// machine ID does not end it for those that start after it. After the
// boot, and where there was none (a user's slinit), the file says.
func TestFirstBootIsSettledForTheBoot(t *testing.T) {
	orig := machineIDPath
	t.Cleanup(func() { machineIDPath = orig; EndBoot() })
	machineIDPath = filepath.Join(t.TempDir(), "machine-id")
	check := func(when string, want bool) {
		t.Helper()
		yes, _ := checkFirstBoot("yes")
		no, _ := checkFirstBoot("no")
		if yes != want || no == want {
			t.Errorf("%s: first-boot = yes is %v, = no is %v; want %v", when, yes, no, want)
		}
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(machineIDPath, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const id = "0123456789abcdef0123456789abcdef\n"

	check("no file", true)
	write(id)
	check("no boot, written", false)

	write("uninitialized\n")
	BeginBoot("")
	write(id)
	check("written during the boot", true)
	EndBoot()
	check("after the boot", false)

	BeginBoot("")
	write("uninitialized\n")
	check("a later boot", false)

	BeginBoot("yes")
	write(id)
	check("command line: yes", true)
	BeginBoot("no")
	write("uninitialized\n")
	check("command line: no", false)
}
