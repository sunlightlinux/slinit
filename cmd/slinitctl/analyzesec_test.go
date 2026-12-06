package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// secLoader is a loader over a fresh service directory and unit
// directory, as main builds one over the instance's.
func secLoader(t *testing.T, files map[string]string) *config.DirLoader {
	t.Helper()
	dir, units := t.TempDir(), t.TempDir()
	for name, body := range files {
		d := dir
		if strings.HasSuffix(name, ".service") {
			d = units
		}
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dl := config.NewDirLoader(service.NewServiceSet(logging.New(logging.LevelError)), []string{dir})
	dl.SetOverlayDirs(nil)
	dl.SetSystemdDirs([]string{units})
	return dl
}

const (
	secBare   = "type = process\ncommand = /bin/true\n"
	secTight  = secBare + "run-as = svc\nprotect-system = strict\nprivate-tmp = yes\nnamespace-net = yes\n"
	secBundle = "type = internal\n"
)

func runSec(t *testing.T, dl *config.DirLoader, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	rc := cmdAnalyzeSecurity(&out, &errOut, args, dl)
	return rc, out.String(), errOut.String()
}

// With names, each service's checks and its overall line; the marks
// follow the locale, as systemd's do.
func TestAnalyzeSecurityDetail(t *testing.T) {
	dl := secLoader(t, map[string]string{"bare": secBare, "unit.service": "[Service]\nExecStart=/bin/true\nPrivateNetwork=yes\n"})
	t.Setenv("LC_ALL", "C.UTF-8")
	rc, out, errOut := runSec(t, dl, "bare", "unit")
	if rc != 0 || errOut != "" {
		t.Fatalf("rc %d, stderr %q", rc, errOut)
	}
	for _, want := range []string{
		"  CHECK ", " SETTING ", " DESCRIPTION ", " EXPOSURE\n",
		"✗ PrivateNetwork= ", " namespace-net ", "Service has access to the host's network",
		"  SupplementaryGroups= ", // not applicable: no mark
		"✓ NotifyAccess= ",
		"→ Overall exposure level for bare: 9.8 UNSAFE\n",
		"✓ PrivateNetwork= ", // the unit
		"→ Overall exposure level for unit: ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	t.Setenv("LC_ALL", "C")
	_, out, _ = runSec(t, dl, "bare")
	if !strings.Contains(out, "- PrivateNetwork= ") || !strings.Contains(out, "+ NotifyAccess= ") ||
		!strings.Contains(out, "-> Overall exposure level for bare: 9.8 UNSAFE") || strings.ContainsAny(out, "✓✗→") {
		t.Errorf("not ASCII in the C locale:\n%s", out)
	}
}

// With no name, every service in the directories with a process to
// confine, by name.
func TestAnalyzeSecurityOverview(t *testing.T) {
	dl := secLoader(t, map[string]string{"zeta": secBare, "alpha": secTight, "group": secBundle})
	rc, out, _ := runSec(t, dl)
	if rc != 0 {
		t.Fatalf("rc %d", rc)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "SERVICE") ||
		!strings.HasPrefix(lines[1], "alpha ") || !strings.HasPrefix(lines[2], "zeta ") ||
		!strings.HasSuffix(lines[2], " 9.8 UNSAFE") {
		t.Errorf("overview:\n%s", out)
	}
}

func TestAnalyzeSecurityJSON(t *testing.T) {
	dl := secLoader(t, map[string]string{"bare": secBare})
	rc, out, _ := runSec(t, dl, "--json=short", "bare")
	if rc != 0 {
		t.Fatalf("rc %d", rc)
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got) != 1 {
		t.Fatalf("%v: %s", err, out)
	}
	s := got[0]
	if s["name"] != "bare" || s["exposure"] != 9.8 || s["level"] != "UNSAFE" || s["path"] == nil {
		t.Errorf("service keys: %v", s)
	}
	checks, _ := s["checks"].([]any)
	if len(checks) != 81 {
		t.Fatalf("%d checks", len(checks))
	}
	byID := map[string]map[string]any{}
	for _, c := range checks {
		m := c.(map[string]any)
		byID[m["id"].(string)] = m
	}
	pn := byID["PrivateNetwork="]
	if pn["ok"] != false || pn["badness"] != 1.0 || pn["range"] != 1.0 || pn["weight"] != 2500.0 || pn["exposure"] != 0.5 {
		t.Errorf("PrivateNetwork=: %v", pn)
	}
	if set, _ := pn["settings"].([]any); len(set) != 1 || set[0] != "namespace-net" {
		t.Errorf("PrivateNetwork= settings: %v", pn["settings"])
	}
	// Not applicable: no verdict, no badness, no exposure.
	for _, k := range []string{"ok", "badness", "exposure"} {
		if _, ok := byID["RemoveIPC="][k]; ok {
			t.Errorf("RemoveIPC= has %q: %v", k, byID["RemoveIPC="])
		}
	}

	_, out, _ = runSec(t, dl, "--json=short")
	var overview []map[string]any
	if err := json.Unmarshal([]byte(out), &overview); err != nil || len(overview) != 1 || overview[0]["checks"] != nil {
		t.Errorf("overview JSON: %v %s", err, out)
	}
}

// --threshold is systemd's: tenths, 0 to 100; above it is a failure.
func TestAnalyzeSecurityThreshold(t *testing.T) {
	dl := secLoader(t, map[string]string{"bare": secBare})
	if rc, _, _ := runSec(t, dl, "--threshold=98", "bare"); rc != 0 {
		t.Errorf("at the threshold: rc %d, want 0", rc)
	}
	rc, out, errOut := runSec(t, dl, "--threshold", "97", "bare")
	if rc != 1 || !strings.Contains(out, "9.8 UNSAFE") || !strings.Contains(errOut, "bare") {
		t.Errorf("above the threshold: rc %d, stderr %q", rc, errOut)
	}
	if rc, _, _ := runSec(t, dl, "--threshold=50"); rc != 1 {
		t.Errorf("overview above the threshold: rc %d, want 1", rc)
	}
	for _, bad := range []string{"--threshold=101", "--threshold=4.5", "--threshold"} {
		if rc, _, errOut := runSec(t, dl, bad, "bare"); rc != exitUsage || errOut == "" {
			t.Errorf("%s: rc %d, want %d", bad, rc, exitUsage)
		}
	}
}

// A name that is not there, or names no process, fails; the others are
// still shown.
func TestAnalyzeSecurityErrors(t *testing.T) {
	dl := secLoader(t, map[string]string{"bare": secBare, "group": secBundle})
	rc, out, errOut := runSec(t, dl, "nosuch", "bare", "group")
	if rc != 1 || !strings.Contains(out, "for bare:") ||
		!strings.Contains(errOut, "nosuch") || !strings.Contains(errOut, "group") {
		t.Errorf("rc %d\nstdout %s\nstderr %s", rc, out, errOut)
	}
}

// The other analyze subcommands refuse analyze security's options, and
// say whose they are.
func TestAnalyzeOptionsBelongToTheirSubcommand(t *testing.T) {
	var ue usageError
	if err := cmdAnalyze(nil, []string{"blame", "--json=short"}); !errors.As(err, &ue) || !strings.Contains(err.Error(), "is for analyze security") {
		t.Errorf("blame --json: %v", err)
	}
	if err := cmdAnalyze(nil, []string{"blame", "--iterations=2"}); err == nil || !strings.Contains(err.Error(), "is for analyze calendar") {
		t.Errorf("blame --iterations: %v", err)
	}
	var buf bytes.Buffer
	if err := runOfflineAnalyze(&buf, []string{"timespan", "--threshold=5", "1s"}, time.Time{}); !errors.As(err, &ue) || !strings.Contains(err.Error(), "is for analyze security") {
		t.Errorf("timespan --threshold: %v", err)
	}
}
