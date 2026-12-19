package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/hostname"
)

func runLine(t *testing.T, args ...string) (string, error) {
	t.Helper()
	opts, err := parseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = dispatch(&out, opts)
	return out.String(), err
}

func nameFiles(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(withPath(&hostname.HostnamePath, filepath.Join(dir, "hostname")))
	t.Cleanup(withPath(&hostname.MachineInfoPath, filepath.Join(dir, "machine-info")))
	os.WriteFile(hostname.HostnamePath, []byte("# the desk one\nceres\n"), 0o644)
	os.WriteFile(hostname.MachineInfoPath, []byte("PRETTY_HOSTNAME=\"Ceres VM\"\n"), 0o644)
}

// "hostnamectl --static" is how scripts read one name; the flags were
// ignored without a NAME, and the whole table came out.
func TestQueryOneName(t *testing.T) {
	nameFiles(t)
	for _, c := range []struct{ args, want string }{
		{"--static", "ceres\n"}, {"status --static", "ceres\n"}, {"hostname --static", "ceres\n"},
		{"--pretty", "Ceres VM\n"}, {"--pretty hostname", "Ceres VM\n"},
	} {
		if got, err := runLine(t, strings.Fields(c.args)...); err != nil || got != c.want {
			t.Errorf("%s: %q, %v, want %q", c.args, got, err, c.want)
		}
	}
	k, _ := runLine(t, "hostname")
	if got, err := runLine(t, "--transient"); err != nil || got != k {
		t.Errorf("--transient: %q, %v, want %q", got, err, k)
	}
	if _, err := runLine(t, "--static", "--pretty"); err == nil {
		t.Error("two names asked for at once")
	}
	if got, _ := runLine(t); !strings.Contains(got, "Static hostname: ceres\n") {
		t.Errorf("status reads the comment of /etc/hostname:\n%s", got)
	}
}

func TestRefusedBeforeAnythingIsWritten(t *testing.T) {
	nameFiles(t)
	before, _ := os.ReadFile(hostname.MachineInfoPath)
	for _, args := range [][]string{
		{"location", "Rack", "4"}, {"--pretty", "hostname", "My", "PC"}, {"status", "x"},
		{"icon-name", "../x"}, {"deployment", "a b"}, {"location", "a\nCHASSIS=vm"}, {"--pretty", "hostname", "a\nb"},
	} {
		if _, err := runLine(t, args...); err == nil {
			t.Errorf("%q accepted", args)
		}
	}
	if after, _ := os.ReadFile(hostname.MachineInfoPath); !bytes.Equal(before, after) {
		t.Errorf("machine-info changed:\n%s", after)
	}
	for _, args := range [][]string{{"location", "Rack 4"}, {"icon-name", "computer-laptop"}, {"deployment", ""}} {
		if _, err := runLine(t, args...); err != nil {
			t.Errorf("%q: %v", args, err)
		}
	}
}
