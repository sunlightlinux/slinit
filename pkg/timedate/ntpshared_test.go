package timedate

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The NTP property needs no authorization, and each read asks slinitctl.
// Many reads at once must not start as many processes, each of which
// connects to slinit as well.
func TestNTPRunningAsksOneAtATime(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "chronyd"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctl, out, busy := filepath.Join(dir, "ctl"), filepath.Join(dir, "log"), filepath.Join(dir, "busy")
	script := "#!/bin/sh\nmkdir " + busy + " 2>/dev/null || { echo overlap >>" + out + "; exit 0; }\n" +
		"sleep 0.05 2>/dev/null\nrmdir " + busy + "\nexit 0\n"
	if err := os.WriteFile(ctl, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(swap(&SlinitctlBin, ctl))
	old := SlinitServiceDirs
	SlinitServiceDirs = []string{dir}
	t.Cleanup(func() { SlinitServiceDirs = old })

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !NTPRunning() {
				t.Error("NTPRunning = false with the service running")
			}
		}()
	}
	wg.Wait()
	if b, _ := os.ReadFile(out); len(b) != 0 {
		t.Errorf("slinitctl ran beside another run %d times", strings.Count(string(b), "overlap"))
	}
}
