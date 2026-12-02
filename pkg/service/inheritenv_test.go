package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pass-environment and unset-environment are documented to filter the
// inherited environment too. Only the variables slinit itself added
// were filtered: whatever the kernel or a login session put in slinit's
// own environment reached the service regardless.
func TestEnvFiltersApplyToTheInheritedEnvironment(t *testing.T) {
	t.Setenv("SLINIT_TEST_INHERITED_SECRET", "leaked")
	t.Setenv("SLINIT_TEST_INHERITED_KEEP", "kept")

	run := func(t *testing.T, setup func(*ProcessService)) string {
		t.Helper()
		set, _ := newTestSet()
		out := filepath.Join(t.TempDir(), "env")
		p := NewProcessService(set, "p")
		p.SetCommand([]string{"/bin/sh", "-c",
			"echo \"secret=$SLINIT_TEST_INHERITED_SECRET keep=$SLINIT_TEST_INHERITED_KEEP\" > " + out + "; exec sleep 30"})
		setup(p)
		set.AddService(p)
		set.StartService(p)
		defer set.StopService(p)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if b, err := os.ReadFile(out); err == nil && strings.HasSuffix(string(b), "\n") {
				return strings.TrimSpace(string(b))
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("the service never wrote its environment")
		return ""
	}

	if got := run(t, func(p *ProcessService) {
		p.Record().SetUnsetEnvironment([]string{"SLINIT_TEST_INHERITED_SECRET"})
	}); got != "secret= keep=kept" {
		t.Errorf("unset-environment: child saw %q, want the unset variable gone", got)
	}
	if got := run(t, func(p *ProcessService) {
		p.Record().SetPassEnvironment([]string{"SLINIT_TEST_INHERITED_KEEP"}, true)
	}); got != "secret= keep=kept" {
		t.Errorf("pass-environment: child saw %q, want only the listed variable", got)
	}
	if got := run(t, func(*ProcessService) {}); got != "secret=leaked keep=kept" {
		t.Errorf("no filter: child saw %q, want everything inherited as before", got)
	}
}

// A narrow allow-list must not take the manager's PATH away: services
// relied on it, and a shell without PATH falls back to a built-in one
// that can include ".". Only unset-environment removes it.
func TestPassEnvironmentKeepsInheritedPATH(t *testing.T) {
	t.Setenv("PATH", "/slinit-test/bin:/usr/bin:/bin")
	set, _ := newTestSet()
	out := filepath.Join(t.TempDir(), "env")
	p := NewProcessService(set, "p")
	p.SetCommand([]string{"/bin/sh", "-c", "echo \"$PATH\" > " + out + "; exec /bin/sleep 30"})
	p.Record().SetPassEnvironment([]string{"LANG"}, true)
	set.AddService(p)
	set.StartService(p)
	defer set.StopService(p)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(out); err == nil && strings.HasSuffix(string(b), "\n") {
			if got := strings.TrimSpace(string(b)); got != "/slinit-test/bin:/usr/bin:/bin" {
				t.Errorf("PATH under pass-environment = %q, want the inherited one", got)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the service never wrote its PATH")
}

// inherit-environment (systemd's PassEnvironment=) filters what the
// child inherits from slinit's own environment and nothing else: the
// service's environment and env-file variables reach it whatever the
// list says, where pass-environment would drop them.
func TestInheritEnvironmentFiltersOnlyTheInherited(t *testing.T) {
	t.Setenv("SLINIT_TEST_INH_A", "a")
	t.Setenv("SLINIT_TEST_INH_B", "b")
	set, _ := newTestSet()
	dir := t.TempDir()
	out, envFile := filepath.Join(dir, "env"), filepath.Join(dir, "file")
	os.WriteFile(envFile, []byte("SLINIT_TEST_FROM_FILE=f\n"), 0o644)
	p := NewProcessService(set, "p")
	p.SetCommand([]string{"/bin/sh", "-c",
		"echo \"a=$SLINIT_TEST_INH_A b=$SLINIT_TEST_INH_B inline=$SLINIT_TEST_INLINE file=$SLINIT_TEST_FROM_FILE path=${PATH:+set}\" > " + out + "; exec sleep 30"})
	p.SetEnvFile(envFile)
	p.Record().SetInlineEnv([]string{"SLINIT_TEST_INLINE=i"})
	p.Record().SetInheritEnvironment([]string{"SLINIT_TEST_INH_A"}, true)
	set.AddService(p)
	set.StartService(p)
	defer set.StopService(p)
	want := "a=a b= inline=i file=f path=set"
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(out); err == nil && strings.HasSuffix(string(b), "\n") {
			if got := strings.TrimSpace(string(b)); got != want {
				t.Errorf("child saw %q, want %q", got, want)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the service never wrote its environment")
}
