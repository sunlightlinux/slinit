package locale

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeLocale puts a script in place of locale(1) that lists ro_RO.utf8. It
// writes a line to the returned log for each run, and one more, "overlap",
// when another run is going on.
func fakeLocale(t *testing.T) (log func() []string) {
	t.Helper()
	dir := t.TempDir()
	bin, out, busy := filepath.Join(dir, "locale"), filepath.Join(dir, "log"), filepath.Join(dir, "busy")
	script := "#!/bin/sh\necho run >>" + out + "\n" +
		"mkdir " + busy + " 2>/dev/null || { echo overlap >>" + out + "; echo ro_RO.utf8; exit 0; }\n" +
		"sleep 0.05 2>/dev/null\nrmdir " + busy + "\necho ro_RO.utf8\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	old := LocaleBin
	LocaleBin = bin
	t.Cleanup(func() { LocaleBin = old })
	return func() []string {
		b, _ := os.ReadFile(out)
		return strings.Fields(string(b))
	}
}

// SetLocale checks its argument before polkit is asked, so any user can
// have it done: it must not start a process for each variable.
func TestAssignmentsListLocalesOnce(t *testing.T) {
	log := fakeLocale(t)
	var items []string
	for _, v := range Variables {
		if v != "LANGUAGE" {
			items = append(items, v+"=ro_RO.UTF-8")
		}
	}
	if _, err := ParseAssignments(items, localeChecker()); err != nil {
		t.Fatal(err)
	}
	if runs := len(log()); runs != 1 {
		t.Errorf("locale ran %d times for %d variables, want once", runs, len(items))
	}
}

// Nor may many calls at once start as many processes.
func TestInstalledLocalesRunsOneAtATime(t *testing.T) {
	log := fakeLocale(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !LocaleInstalled("ro_RO.UTF-8") || LocaleInstalled("xx_XX.UTF-8") {
				t.Error("wrong answer for an installed or a missing locale")
			}
		}()
	}
	wg.Wait()
	for _, l := range log() {
		if l == "overlap" {
			t.Fatalf("locale ran more than once at a time: %q", log())
		}
	}
}
