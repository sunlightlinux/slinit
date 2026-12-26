package main

import (
	"regexp"
	"strings"
	"testing"
)

// A wait entry holds back the entries after it; they all started at once.
func TestWaitHoldsBackLaterEntries(t *testing.T) {
	for _, c := range []struct {
		name, inittab string
		d             dialect
		want          map[string]string // command -> the commands it is after
	}{
		{"sysvinit", `
b1::bootwait:/bin/fsck
a1:2345:once:/bin/early
w3:3:wait:/bin/rc3
w5:5:wait:/bin/rc5
d1:35:respawn:/bin/daemon
d2:3:respawn:/bin/only3
d3:4:respawn:/bin/only4
si::sysinit:/bin/sys
of:3:off:/bin/off
`, dialectSysv, map[string]string{
			"/bin/fsck": "", "/bin/sys": "", "/bin/off": "",
			"/bin/early": "/bin/fsck", "/bin/rc3": "/bin/fsck", "/bin/rc5": "/bin/fsck",
			"/bin/daemon": "/bin/fsck /bin/rc3 /bin/rc5",
			"/bin/only3":  "/bin/fsck /bin/rc3", "/bin/only4": "/bin/fsck",
		}},
		{"busybox", `
::respawn:/bin/daemon
::once:/bin/task
::wait:/bin/w1
::wait:/bin/w2
::sysinit:/bin/sys
`, dialectBusybox, map[string]string{
			"/bin/sys": "", "/bin/w1": "", "/bin/w2": "/bin/w1",
			"/bin/daemon": "/bin/w1 /bin/w2", "/bin/task": "/bin/w1 /bin/w2",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			entries, errs := parseInittab(strings.NewReader(c.inittab))
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			res := convert(entries, c.d)
			if len(res.services) != len(c.want) {
				t.Fatalf("%d services, want %d: %v", len(res.services), len(c.want), res.warnings)
			}
			command := map[string]string{}
			for name, body := range res.services {
				command[name] = regexp.MustCompile(`(?m)^command = (.*)$`).FindStringSubmatch(body)[1]
			}
			for name, body := range res.services {
				var after []string
				for _, m := range regexp.MustCompile(`(?m)^after: (.*)$`).FindAllStringSubmatch(body, -1) {
					after = append(after, command[m[1]])
				}
				if got := strings.Join(after, " "); got != c.want[command[name]] {
					t.Errorf("%s is after %q, want %q", command[name], got, c.want[command[name]])
				}
			}
		})
	}
}

// openrc's inittab for busybox is three lines of /sbin/openrc with no id:
// one was converted and the other two refused, asking for an id that in
// busybox is a tty. They are all written, and sysinit entries keep their
// order.
func TestBusyboxEntriesOfOneProgram(t *testing.T) {
	entries, errs := parseInittab(strings.NewReader(
		"::sysinit:/sbin/openrc sysinit\n::sysinit:/sbin/openrc boot\n::wait:/sbin/openrc default\n"))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	res := convert(entries, dialectBusybox)
	if len(res.services) != 3 || len(res.warnings) != 0 {
		t.Fatalf("%d services, warnings %v", len(res.services), res.warnings)
	}
	for name, want := range map[string]string{
		"openrc": "openrc sysinit", "openrc-2": "openrc boot", "openrc-3": "openrc default",
	} {
		if !strings.Contains(res.services[name], "command = /sbin/"+want+"\n") {
			t.Errorf("%s:\n%s", name, res.services[name])
		}
	}
	if !strings.Contains(res.services["openrc-2"], "after: openrc\n") {
		t.Errorf("the second sysinit entry is not after the first:\n%s", res.services["openrc-2"])
	}
}
