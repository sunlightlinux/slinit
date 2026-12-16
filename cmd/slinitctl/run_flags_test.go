package main

import (
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// systemd-run's --uid/--gid, --working-directory and --on-calendar become
// run's settings; the combinations systemd-run refuses are usage errors.
func TestRunExtraLines(t *testing.T) {
	runAs := ""
	lines, err := runExtraLines(&runAs, "builder", "users", "/srv/build", "Mon *-*-* 03:00", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if runAs != "builder:users" {
		t.Errorf("run-as = %q, want builder:users", runAs)
	}
	for _, want := range []string{"working-dir = /srv/build", "start-on-calendar = Mon *-*-* 03:00"} {
		if !slices.Contains(lines, want) {
			t.Errorf("missing %q in %q", want, lines)
		}
	}

	for name, c := range map[string]struct {
		runAs, uid, gid, dir, cal, active string
		wait                              bool
	}{
		"run-as and uid":       {runAs: "a", uid: "b"},
		"gid alone":            {gid: "users"},
		"relative dir":         {dir: "build"},
		"calendar and active":  {cal: "daily", active: "5s"},
		"calendar and wait":    {cal: "daily", wait: true},
		"bad calendar":         {cal: "every blue moon"},
		"newline in directory": {dir: "/srv\nx"},
	} {
		ra := c.runAs
		if _, err := runExtraLines(&ra, c.uid, c.gid, c.dir, c.cal, c.active, c.wait); err == nil {
			t.Errorf("%s: accepted", name)
		} else if _, ok := err.(usageError); !ok {
			t.Errorf("%s: %v is not a usage error", name, err)
		}
	}
}

// A value with a line break would put settings of its own into the
// description (or the env-file): refused before anything is written.
func TestRunRefusesLineBreaks(t *testing.T) {
	for _, args := range [][]string{
		{"--description=x\nrun-as = root"},
		{"--unit=x\ny"},
		{"--slice=a.slice\nnice = -5"},
		{"--run-as=nobody\ncgroup = /sys/fs/cgroup"},
		{"--setenv=A=1\n!clear"},
		{"-p", "nice=5\nrun-as = root"},
		{"--description=x\ry"},
	} {
		conn, peer := net.Pipe()
		conn.Close()
		peer.Close()
		err := cmdRun(conn, append(args, "--", "/bin/true"))
		if _, ok := err.(usageError); !ok || !strings.Contains(err.Error(), "line break") {
			t.Errorf("%q: %v, want a usage error about the line break", args, err)
		}
	}
}

// working-dir and env-file expand $VAR when they are read: the paths run
// writes must come back as given.
func TestRunPathsAreLiteral(t *testing.T) {
	t.Setenv("b", "expanded")
	runAs := ""
	lines, err := runExtraLines(&runAs, "", "", "/srv/a$b/$$c", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	body := buildRunBody("process", "", []string{"/bin/true"}, "", "", "", "/run/slinit.d/x$b.env", lines)
	desc, err := config.Parse(strings.NewReader(body), "svc", "test")
	if err != nil {
		t.Fatal(err)
	}
	if desc.WorkingDir != "/srv/a$b/$$c" {
		t.Errorf("working-dir %q", desc.WorkingDir)
	}
	if !slices.Contains(desc.EnvFiles, "/run/slinit.d/x$b.env") {
		t.Errorf("env-file %q", desc.EnvFiles)
	}
}

func TestImportedVars(t *testing.T) {
	env := []string{"DISPLAY=:0", "WAYLAND_DISPLAY=wayland-0", "XDG_SESSION_TYPE=wayland", "XDG_CURRENT_DESKTOP=KDE", "HOME=/home/u", "EMPTY="}
	got := importedVars([]string{"DISPLAY", "XDG_*", "MISSING", "EMPTY"}, env)
	want := []string{"DISPLAY=:0", "XDG_SESSION_TYPE=wayland", "XDG_CURRENT_DESKTOP=KDE", "EMPTY="}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if all := importedVars(nil, env); len(all) != len(env) {
		t.Errorf("no names: %d of %d imported", len(all), len(env))
	}
}
