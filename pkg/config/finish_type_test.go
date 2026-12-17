package config

import (
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// finish-command reaches a scripted and a bgprocess service too, with
// hook-timeout, and no longer says it is ignored.
func TestFinishCommandOnEveryType(t *testing.T) {
	for _, typ := range []string{"scripted", "bgprocess", "process"} {
		dir := t.TempDir()
		body := "type = " + typ + "\ncommand = /bin/true\nfinish-command = /bin/echo done\nhook-timeout = 7\n"
		if typ == "bgprocess" {
			body += "pid-file = " + dir + "/pid\n"
		}
		writeServiceFile(t, dir, "svc", body)

		var got []string
		old := OnIgnoredSetting
		OnIgnoredSetting = func(svc, setting, value, reason string) {
			got = append(got, svc+"|"+setting+"|"+value+"|"+reason)
		}
		ss := service.NewServiceSet(&testReloadLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		svc, err := loader.LoadService("svc")
		OnIgnoredSetting = old
		if err != nil {
			t.Fatalf("%s: load failed: %v", typ, err)
		}
		if len(got) != 0 {
			t.Errorf("type = %s: ignored settings %q", typ, got)
		}
		if show := service.RenderShow(svc); !strings.Contains(show, "ExecStopPost=/bin/echo done") {
			t.Errorf("type = %s: finish-command not set: %s", typ, show)
		}
	}
}

// hook-timeout bounds it on every type; without it the bound is 5 s.
func TestFinishCommandHookTimeoutOnEveryType(t *testing.T) {
	for _, typ := range []string{"scripted", "bgprocess"} {
		dir := t.TempDir()
		body := "type = " + typ + "\ncommand = /bin/true\nfinish-command = /bin/sleep 60\nhook-timeout = 0.2\n"
		if typ == "bgprocess" {
			body = "type = bgprocess\ncommand = /bin/sh -c \"sleep 60 & echo $$! > " + dir + "/pid\"\npid-file = " + dir +
				"/pid\nfinish-command = /bin/sleep 60\nhook-timeout = 0.2\n"
		}
		writeServiceFile(t, dir, "svc", body)
		ss := service.NewServiceSet(&testReloadLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		svc, err := loader.LoadService("svc")
		if err != nil {
			t.Fatal(err)
		}
		ss.StartService(svc)
		waitStarted(t, svc)
		ss.StopService(svc)
		begin := time.Now()
		for svc.State() != service.StateStopped && time.Since(begin) < 10*time.Second {
			time.Sleep(10 * time.Millisecond)
		}
		if d := time.Since(begin); d > 4*time.Second {
			t.Errorf("%s: STOPPED after %v, want hook-timeout = 0.2 to end the finish-command", typ, d)
		}
	}
}
