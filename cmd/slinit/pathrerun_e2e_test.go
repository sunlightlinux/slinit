package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitLines waits until path holds n lines, and returns what it holds.
func waitLines(path string, n int) string {
	var b []byte
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if b, _ = os.ReadFile(path); strings.Count(string(b), "\n") >= n {
			break
		}
	}
	return string(b)
}

// A scripted job with start-on-path-rerun runs at every change of its
// path, not at the first alone; and a service a condition skipped is
// started by a later change once its condition holds.
func TestPathActivationOfAStartedService(t *testing.T) {
	dir := t.TempDir()
	spool := filepath.Join(dir, "spool")
	conf := filepath.Join(dir, "conf")
	gate := filepath.Join(dir, "gate")
	if err := os.Mkdir(spool, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	writeService(t, dir, "boot", "type = internal\nwaits-for: job\nwaits-for: gated\n")
	// The job takes the files there are when it starts, and notes them.
	job := filepath.Join(dir, "job.sh")
	if err := os.WriteFile(job, []byte("#!/bin/sh\ncd "+spool+" || exit 1\nfor f in *; do rm -f \"$f\"; echo \"$f\" >> "+dir+"/runs; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeService(t, dir, "job", "type = scripted\nmanual = yes\nstart-on-path-rerun = yes\ncommand = "+job+
		"\nstart-on-directory-not-empty = "+spool+"\n")
	writeService(t, dir, "gated", "type = process\ncommand = /bin/sh -c \"echo up > "+dir+"/gated; exec sleep 100\"\n"+
		"start-on-path-changed = "+conf+"\ncondition-path-exists = "+gate+"\n")
	startNS(t, dir, `exec "$B/slinit" -u -d "$D/sd" -p "$D/sock" >"$D/log" 2>&1`)
	log := func() string { b, _ := os.ReadFile(filepath.Join(dir, "log")); return string(b) }

	want := ""
	for _, f := range []string{"one", "two", "three"} {
		if err := os.WriteFile(filepath.Join(spool, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		want += f + "\n"
		if got := waitLines(filepath.Join(dir, "runs"), strings.Count(want, "\n")); got != want {
			t.Fatalf("after %q the job has taken %q, want %q\nslinit log:\n%s", f, got, want, log())
		}
	}

	// gated was skipped at boot. Its path fires at each change, with the
	// condition checked again each time.
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := waitFile(t, filepath.Join(dir, "gated"), 15*time.Second); got == "" {
		t.Errorf("the skipped service was not started by a later change\nslinit log:\n%s", log())
	}
}

// start-on-path-exists-glob starts the service for each file that matches,
// named in TRIGGER_PATH.
func TestPathGlobActivation(t *testing.T) {
	dir := t.TempDir()
	spool := filepath.Join(dir, "spool")
	job := filepath.Join(dir, "job.sh")
	if err := os.WriteFile(job, []byte("#!/bin/sh\nrm -f \"$TRIGGER_PATH\"\necho \"$TRIGGER_PATH\" >> "+dir+"/runs\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeService(t, dir, "boot", "type = internal\nwaits-for: job\n")
	writeService(t, dir, "job", "type = process\nrestart = no\nmanual = yes\ncommand = "+job+
		"\nstart-on-path-exists-glob = "+spool+"/{*.req,*.job}\n")
	startNS(t, dir, `exec "$B/slinit" -u -d "$D/sd" -p "$D/sock" >"$D/log" 2>&1`)
	if err := os.Mkdir(spool, 0o755); err != nil {
		t.Fatal(err)
	}
	want := ""
	for _, f := range []string{"no.tmp", "one.req", ".no.req", "two.job", "three.req"} {
		p := filepath.Join(spool, f)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(f, "no") {
			continue
		}
		want += p + "\n"
		if got := waitLines(filepath.Join(dir, "runs"), strings.Count(want, "\n")); got != want {
			log, _ := os.ReadFile(filepath.Join(dir, "log"))
			t.Fatalf("after %q the job ran for %q, want %q\nslinit log:\n%s", f, got, want, log)
		}
	}
}
