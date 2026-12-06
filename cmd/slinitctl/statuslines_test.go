package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// status -n N shows the last N lines of the service's log, -n 0 none;
// a service whose output is kept nowhere status could read says so in
// one line, as catlog does, instead of showing nothing.
func TestStatusLines(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no slinit-journalctl: the buffer is read
	set, conn := editTestDaemon(t)
	talker := service.NewProcessService(set, "talker")
	talker.SetCommand([]string{"/bin/sh", "-c", "for i in 1 2 3 4 5; do echo line$i; done; exec /bin/sleep 30"})
	talker.SetLogType(service.LogToBuffer)
	set.AddService(talker)
	mute := service.NewProcessService(set, "mute")
	mute.SetCommand([]string{"/bin/sleep", "30"})
	set.AddService(mute)
	milestone := service.NewInternalService(set, "milestone")
	set.AddService(milestone)
	for _, s := range []service.Service{talker, mute, milestone} {
		set.StartService(s)
		defer set.StopService(s)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if lb := talker.GetLogBuffer(); lb != nil && bytes.Contains(lb.GetBuffer(), []byte("line5")) && mute.State() == service.StateStarted {
			break
		}
	}

	status := func(name string, lines int) string {
		return captureStdout(t, func() {
			if err := cmdStatusN(conn, name, false, lines); err != nil {
				t.Error(err)
			}
		})
	}
	out := status("talker", 2)
	if !strings.Contains(out, "    line4\n    line5\n") || strings.Contains(out, "line3") {
		t.Errorf("-n 2:\n%s", out)
	}
	if out := status("talker", 0); strings.Contains(out, "line") {
		t.Errorf("-n 0 printed log lines:\n%s", out)
	}
	if out := status("mute", 10); !strings.Contains(out, "  Log:     none kept for status to show (log-type = buffer") {
		t.Errorf("a service with no log says nothing of it:\n%s", out)
	}
	if out := status("mute", 0); strings.Contains(out, "Log:") {
		t.Errorf("-n 0 still printed the hint:\n%s", out)
	}
	if out := status("milestone", 10); strings.Contains(out, "Log:") {
		t.Errorf("an internal service, which has no output, got the hint:\n%s", out)
	}
}

func TestParseLinesFlag(t *testing.T) {
	for _, c := range []struct {
		args []string
		n    int
		rest string
		bad  bool
	}{
		{[]string{"web"}, 10, "web", false},
		{[]string{"-n", "3", "web"}, 3, "web", false},
		{[]string{"--lines=0", "web"}, 0, "web", false},
		{[]string{"-n5", "web"}, 5, "web", false},
		{[]string{"--lines", "x", "web"}, 0, "", true},
		{[]string{"-n", "-1"}, 0, "", true},
		{[]string{"-n"}, 0, "", true},
	} {
		n, rest, err := parseLinesFlag(c.args)
		if (err != nil) != c.bad || (!c.bad && (n != c.n || strings.Join(rest, " ") != c.rest)) {
			t.Errorf("%q: %d %q %v", c.args, n, rest, err)
		}
	}
}
