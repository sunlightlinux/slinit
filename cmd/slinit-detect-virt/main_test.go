package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// fake replaces the probes for one test.
func fake(t *testing.T, container, vm string, userns bool, chroot func() (bool, error)) {
	t.Helper()
	saved := []any{detectAny, detectContainer, detectVM, inUserns, inChroot}
	t.Cleanup(func() {
		detectAny = saved[0].(func() string)
		detectContainer = saved[1].(func() string)
		detectVM = saved[2].(func() string)
		inUserns = saved[3].(func() bool)
		inChroot = saved[4].(func() (bool, error))
	})
	detectContainer = func() string { return container }
	detectVM = func() string { return vm }
	detectAny = func() string {
		if container != "" {
			return container
		}
		return vm
	}
	inUserns = func() bool { return userns }
	inChroot = chroot
}

func TestRun(t *testing.T) {
	no := func() (bool, error) { return false, nil }
	yes := func() (bool, error) { return true, nil }
	for _, tc := range []struct {
		name          string
		container, vm string
		userns        bool
		chroot        func() (bool, error)
		args          []string
		out           string
		code          int
	}{
		{name: "bare metal", args: nil, out: "none\n", code: 1},
		{name: "vm", vm: "kvm", out: "kvm\n", code: 0},
		{name: "container beats vm", container: "docker", vm: "kvm", out: "docker\n"},
		{name: "--vm sees through", container: "docker", vm: "kvm", args: []string{"--vm"}, out: "kvm\n"},
		{name: "-v none", container: "docker", args: []string{"-v"}, out: "none\n", code: 1},
		{name: "-c", container: "lxc", vm: "kvm", args: []string{"-c"}, out: "lxc\n"},
		{name: "-c none", vm: "kvm", args: []string{"--container"}, out: "none\n", code: 1},
		{name: "quiet", vm: "kvm", args: []string{"-q"}, out: ""},
		{name: "bundled", vm: "kvm", args: []string{"-cq"}, out: "", code: 1},
		{name: "last mode wins", container: "lxc", vm: "kvm", args: []string{"-c", "-v"}, out: "kvm\n"},
		{name: "userns", userns: true, args: []string{"--private-users"}, out: "", code: 0},
		{name: "no userns", args: []string{"--private-users"}, out: "", code: 1},
		{name: "chroot", chroot: yes, args: []string{"-r"}, out: "", code: 0},
		{name: "not chroot", chroot: no, args: []string{"--chroot"}, out: "", code: 1},
		{name: "chroot unknown", chroot: func() (bool, error) { return false, errors.New("denied") }, args: []string{"-r"}, code: 1},
		{name: "bad option", args: []string{"-x"}, code: 1},
		{name: "argument", args: []string{"kvm"}, code: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake(t, tc.container, tc.vm, tc.userns, tc.chroot)
			var out, errb bytes.Buffer
			code := run(tc.args, &out, &errb)
			if code != tc.code || out.String() != tc.out {
				t.Fatalf("run(%q) = %d %q (stderr %q), want %d %q", tc.args, code, out.String(), errb.String(), tc.code, tc.out)
			}
		})
	}
}

// --list prints "none" first and then every id, one per line.
func TestList(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"--list"}, &out, &bytes.Buffer{}); code != 0 {
		t.Fatalf("--list exit %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if lines[0] != "none" {
		t.Fatalf("first line %q, want none", lines[0])
	}
	got := map[string]bool{}
	for _, l := range lines {
		got[l] = true
	}
	for _, id := range []string{"kvm", "qemu", "docker", "systemd-nspawn", "container-other"} {
		if !got[id] {
			t.Errorf("--list lacks %q", id)
		}
	}
}

func TestRunCVM(t *testing.T) {
	saved := detectCVM
	t.Cleanup(func() { detectCVM = saved })
	for _, tc := range []struct {
		id   string
		args []string
		out  string
		code int
	}{
		{"none", []string{"--cvm"}, "none\n", 1},
		{"sev-snp", []string{"--cvm"}, "sev-snp\n", 0},
		{"tdx", []string{"--cvm", "-q"}, "", 0},
		{"none", []string{"-q", "--cvm"}, "", 1},
	} {
		detectCVM = func() string { return tc.id }
		var out, errb bytes.Buffer
		if code := run(tc.args, &out, &errb); code != tc.code || out.String() != tc.out {
			t.Errorf("%v with %s: code %d out %q, want %d %q", tc.args, tc.id, code, out.String(), tc.code, tc.out)
		}
	}
	var out bytes.Buffer
	if code := run([]string{"--list-cvm"}, &out, &out); code != 0 || out.String() != "none\nsev\nsev-es\nsev-snp\ntdx\nprotvirt\ncca\n" {
		t.Errorf("--list-cvm: %d %q", code, out.String())
	}
	// A list is printed as soon as it is read, as systemd's: a mode after
	// it does not run.
	out.Reset()
	if code := run([]string{"--list-cvm", "--cvm"}, &out, &out); code != 0 || !strings.HasPrefix(out.String(), "none\nsev\n") {
		t.Errorf("--list-cvm --cvm: %d %q", code, out.String())
	}
}
