package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestIsInterpreter(t *testing.T) {
	yes := []string{"/bin/sh", "/bin/bash", "/usr/bin/python3", "/usr/bin/python3.12", "/usr/bin/perl", "/usr/bin/lua5.4"}
	no := []string{"/usr/sbin/nginx", "/usr/bin/foo", "/bin/true", "/usr/bin/perldoc"}
	for _, p := range yes {
		if interpreterName(p, p) == "" {
			t.Errorf("interpreterName(%q) is empty", p)
		}
	}
	for _, p := range no {
		if interpreterName(p, p) != "" {
			t.Errorf("interpreterName(%q) is set", p)
		}
	}
}

// TestInterpretedMatchesScriptPath spawns `sh SCRIPT` and verifies
// --interpreted + --name=SCRIPT-basename matches the process, whereas
// without --interpreted the comm would just be "sh".
func TestInterpretedMatchesScriptPath(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skipf("no sh: %v", err)
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "myservice.sh")
	// Long-running loop the parent will kill in Cleanup.
	body := "#!/bin/sh\nwhile true; do sleep 1; done\n"
	if err := os.WriteFile(script, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(shPath, script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	// Give the kernel a beat to populate /proc/PID/{exe,cmdline}.
	time.Sleep(150 * time.Millisecond)

	// Without --interpreted: comm is "sh", so matching on "myservice.sh" fails.
	m := MatchCriteria{Name: "myservice.sh", UID: -1}
	if processMatches(pid, m) {
		t.Error("plain --name should NOT match interpreter comm")
	}

	// With --interpreted: name comparison switches to argv[1] basename.
	m.Interpreted = true
	if !processMatches(pid, m) {
		t.Error("--interpreted --name=myservice.sh should match")
	}

	if busybox := interpreterName("/bin/busybox", "-sh"); busybox != "sh" {
		t.Errorf("busybox called as -sh is %q", busybox)
	}

	// Exec path: without --interpreted, exe is sh, not the script.
	m = MatchCriteria{Exec: script, UID: -1}
	if processMatches(pid, m) {
		t.Error("plain --exec should NOT match script when process is sh")
	}
	m.Interpreted = true
	if !processMatches(pid, m) {
		t.Error("--interpreted --exec=SCRIPT should match interpreter+script")
	}
}

func TestScriptArg(t *testing.T) {
	for _, tc := range []struct {
		lang string
		args []string
		want string
	}{
		{"python", []string{"/usr/sbin/d"}, "/usr/sbin/d"},
		{"python", []string{"-u", "/usr/sbin/d", "-c", "conf"}, "/usr/sbin/d"},
		{"sh", []string{"-e", "/usr/sbin/d"}, "/usr/sbin/d"},
		{"sh", []string{"--", "/usr/sbin/d"}, "/usr/sbin/d"},
		{"sh", []string{"-ec", "/usr/sbin/d"}, ""},
		{"sh", []string{"-s", "/usr/sbin/d"}, ""},
		{"python", []string{"-m", "/usr/sbin/d"}, ""},
		{"perl", []string{"-we", "/usr/sbin/d"}, ""},
		{"sh", []string{"-", "/usr/sbin/d"}, ""},
		{"sh", nil, ""},
	} {
		if got := scriptArg(tc.lang, tc.args); got != tc.want {
			t.Errorf("scriptArg(%s, %q) = %q, want %q", tc.lang, tc.args, got, tc.want)
		}
	}
}

func TestShebangProgram(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d")
	for body, want := range map[string]string{
		"#!/bin/sh -e\n:\n":                       "/bin/sh",
		"#! /usr/bin/env python3\n":               "python3",
		"#!/usr/bin/env -S A=b python3 -u\nx = 1": "python3",
		"#!\n":     "",
		"\x7fELF":  "",
		"":         "",
		"#!/bin/x": "/bin/x",
	} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := shebangProgram(path); got != want {
			t.Errorf("shebangProgram(%q) = %q, want %q", body, got, want)
		}
	}
}

// startReady starts argv and waits until it has written to its stdout.
func startReady(t *testing.T, argv ...string) int {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe() // held open: what the process waits for
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatalf("%q did not start: %v", argv, err)
	}
	return cmd.Process.Pid
}

// TestPidfileOfScriptDaemon: the exe of a script's process is the
// interpreter, so --exec SCRIPT with a --pidfile never matched the daemon
// the pidfile named: each --start ran one more, --stop stopped none. A
// pid that something else has by now still does not match.
func TestPidfileOfScriptDaemon(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "scriptdaemon")
	other := filepath.Join(dir, "other")
	for _, p := range []string{script, other} {
		if err := os.WriteFile(p, []byte("#!/bin/sh -e\necho ready\nread x\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	byEnv := filepath.Join(dir, "byenv")
	if err := os.WriteFile(byEnv, []byte("#!/usr/bin/env sh\necho ready\nread x\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		what string
		argv []string
		exec string
		name string
		want bool
	}{
		{"script", []string{script, "arg"}, script, "", true},
		{"script by env", []string{byEnv}, byEnv, "", true},
		{"script and name", []string{byEnv}, byEnv, "byenv", true},
		{"wrong name", []string{byEnv}, byEnv, "nope", false},
		{"another script", []string{other}, script, "", false},
		{"script as a program's text", []string{"/bin/sh", "-c", "echo ready; read x; :", script}, script, "", false},
		{"script as another program's argument", []string{"tail", "-f", script}, script, "", false},
	} {
		pid := startReady(t, tc.argv...)
		pidfile := filepath.Join(t.TempDir(), "svc.pid")
		if err := os.WriteFile(pidfile, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := FindMatchingPIDs(MatchCriteria{Exec: tc.exec, Name: tc.name, PidFile: pidfile, UID: -1})
		if err != nil {
			t.Fatal(err)
		}
		if (len(got) == 1) != tc.want {
			t.Errorf("%s: matched %v, want a match: %v", tc.what, got, tc.want)
		}
	}
}

// TestMultiCallIsNoInterpreter: /bin/sh and vi are both busybox, so that
// the program of a "#!/bin/sh" line is the file every applet runs. What it
// was called as tells whether it interprets the script or shows it.
func TestMultiCallIsNoInterpreter(t *testing.T) {
	dir := t.TempDir()
	multicall := copySelf(t, filepath.Join(dir, "multicall"))
	interp := filepath.Join(dir, "mysh") // no name that is known
	if err := os.Symlink(multicall, interp); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "scriptdaemon")
	if err := os.WriteFile(script, []byte("#!"+interp+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for argv0, want := range map[string]bool{interp: true, "mysh": true, "vi": false, "/usr/bin/tail": false} {
		pid, pidfile := startAs(t, multicall, argv0, script)
		if got := found(t, MatchCriteria{Exec: script, PidFile: pidfile}); got != want {
			t.Errorf("called as %s, by its pidfile: %v, want %v", argv0, got, want)
		}
		if got := processMatches(pid, MatchCriteria{Exec: script, Interpreted: true, UID: -1}); got != want {
			t.Errorf("called as %s, --interpreted: %v, want %v", argv0, got, want)
		}
	}
}

// TestInterpretedWithoutScript: --interpreted asks for a script. An
// interpreter that runs none is not the daemon, whichever is named.
func TestInterpretedWithoutScript(t *testing.T) {
	sh, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Skip(err)
	}
	pid := startReady(t, sh, "-c", "echo ready; read x; :")
	name := commOf(pid)
	for _, m := range []MatchCriteria{{Exec: sh, UID: -1}, {Name: name, UID: -1}} {
		if !processMatches(pid, m) {
			t.Errorf("exec=%q name=%q: not matched without --interpreted", m.Exec, m.Name)
		}
		m.Interpreted = true
		if processMatches(pid, m) {
			t.Errorf("exec=%q name=%q: matched with --interpreted", m.Exec, m.Name)
		}
	}
}
