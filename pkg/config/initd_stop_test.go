package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// hanging is a depend that notes in dir that it runs, and the pid of what
// it waits for, and never ends.
func hanging(dir string) string {
	return orc + "depend() { sleep 7777 & echo $! >" + dir + "/$RC_SVCNAME; wait; }\n"
}

// begun waits until n scripts run, and returns the pids in dir.
func begun(t *testing.T, dir string, n int) (pids []int) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		pids = nil
		files, _ := filepath.Glob(dir + "/*")
		for _, f := range files {
			data, _ := os.ReadFile(f)
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				pids = append(pids, pid)
			}
		}
		if len(pids) >= n {
			return pids
		}
		if time.Now().After(end) {
			t.Fatalf("%d scripts run, want %d", len(pids), n)
		}
	}
}

// A shutdown ends the scripts that are run for their dependencies, without
// the lock or under it. The next one of a row was started when the kill of
// all processes had ended the one before, and lived on over a soft reboot.
func TestShutdownStopsScripts(t *testing.T) {
	for _, tc := range []struct {
		how  string
		runs int // at once
	}{{"PrepareLoad", 1}, {"LoadService", 1}, {"provider", 8}} {
		t.Run(tc.how, func(t *testing.T) {
			pids := t.TempDir()
			scripts := map[string]string{"web": orc + "depend() { need virt; }\n"}
			native := "type = internal\n"
			for i := range 12 {
				name := fmt.Sprintf("h%02d", i)
				scripts[name] = hanging(pids)
				native += "waits-for = " + name + "\n"
				if tc.how == "provider" {
					scripts[name] += "# provide virt\n"
				}
			}
			l, _ := initdLoader(t, scripts)
			l.set.SetLoader(l)
			if err := os.WriteFile(filepath.Join(l.dirs[0], "all"), []byte(native), 0o644); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				switch tc.how {
				case "PrepareLoad":
					l.set.PrepareLoad("all", false)
				case "provider":
					l.set.PrepareLoad("web", false)
				default:
					l.set.WithGraphLock(func() {
						_, err := l.set.LoadService("all")
						done <- err
					})
					return
				}
				done <- nil
			}()
			begun(t, pids, tc.runs)
			l.set.StopAllServices(service.ShutdownSoftReboot)
			select {
			case err := <-done:
				if tc.how == "LoadService" && err == nil {
					t.Error("loaded without the dependencies")
				}
			case <-time.After(60 * time.Second):
				t.Fatal("it goes on")
			}
			files, _ := filepath.Glob(pids + "/*")
			if len(files) != tc.runs {
				t.Errorf("%d scripts were run, want the %d before the shutdown", len(files), tc.runs)
			}
			for _, pid := range begun(t, pids, 1) {
				for end := time.Now().Add(20 * time.Second); running(pid); time.Sleep(5 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatalf("%d still runs", pid)
					}
				}
			}
		})
	}
}

// After that no load runs one, and one that needs none still works.
func TestNoScriptInAShutdown(t *testing.T) {
	pids := t.TempDir()
	l, _ := initdLoader(t, map[string]string{
		"web":  orc + "depend() { echo 1 >" + pids + "/web; need net; }\n",
		"mail": orc + "depend() { need virt; }\n",
		"dns":  orc + "# provide virt\ndepend() { echo 1 >" + pids + "/dns; }\n",
		"lsb":  "#!/bin/sh\n### BEGIN INIT INFO\n# Provides: lsb\n### END INIT INFO\n",
	})
	l.set.SetLoader(l)
	if _, err := ParseOpenRCDepend(l.initDScript("mail")); err != nil { // read before
		t.Fatal(err)
	}
	l.set.StopAllServices(service.ShutdownReboot)
	for _, name := range []string{"web", "mail"} {
		l.set.PrepareLoad(name, false)
		if _, err := l.set.LoadService(name); err == nil || !strings.Contains(err.Error(), "shutting down") {
			t.Errorf("%s: %v, want that slinit is shutting down", name, err)
		}
	}
	if files, _ := filepath.Glob(pids + "/*"); len(files) != 0 {
		t.Errorf("run: %v", files)
	}
	if _, err := l.set.LoadService("lsb"); err != nil {
		t.Error(err)
	}
}
