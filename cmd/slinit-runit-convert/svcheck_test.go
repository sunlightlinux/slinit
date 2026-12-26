package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// convertScriptOf converts a service with this run script and reads the result
// back as slinit does.
func convertScriptOf(t *testing.T, run string) (*config.ServiceDescription, []warning) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "my svc")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte(run), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, warns, err := convertService(dir)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	emitSlinitFile(&buf, cfg)
	desc, err := config.Parse(&buf, "svc", "svc")
	if err != nil {
		t.Fatalf("does not parse: %v", err)
	}
	return desc, warns
}

func warned(warns []warning) bool {
	return slices.ContainsFunc(warns, func(w warning) bool {
		return w.level == "WARN" && strings.Contains(w.msg, "nothing answers under slinit")
	})
}

// The script does more than check and exec, so a shell still runs it. With
// the check in it, it exited 1 on every start.
func TestWrappedScriptRunsWithoutItsChecks(t *testing.T) {
	desc, warns := convertScriptOf(t, `#!/bin/sh -e
sv check dbus >/dev/null 2>&1 || exit 1
sv -w 5 check udevd elogind || exit 1 # both
if [ -d / ]; then OPTS=up; fi
exec echo "$OPTS" "$(basename "$0")" $-
`)
	if !slices.Equal(desc.WaitsFor, []string{"dbus", "udevd", "elogind"}) {
		t.Errorf("waits-for %v", desc.WaitsFor)
	}
	if warned(warns) {
		t.Errorf("warnings: %v", warns)
	}
	out, err := exec.Command(desc.Command[0], desc.Command[1:]...).CombinedOutput()
	f := strings.Fields(string(out))
	if err != nil || len(f) != 3 || f[0] != "up" || f[1] != "run" || !strings.Contains(f[2], "e") {
		t.Errorf("%q: %v, output %q; want up, run and an option e", desc.Command, err, out)
	}
}

// Anything but a plain, unconditional check is not touched, and is
// answered by the sv of --with-sv.
func TestOtherUsesOfSvAreKept(t *testing.T) {
	for _, body := range []string{
		"if [ -e /x ]; then\n  sv check dbus || exit 1\nfi\n",
		"dep() {\n  sv check dbus || exit 1\n}\ndep\n",
		"[ -e /x ] &&\n  sv check dbus || exit 1\n",
		"[ -e /x ] && sv check dbus\n",
		"sv check dbus || sleep 1\n",
		"sv start dbus || exit 1\n",
		"sv check \"$DEP\" || exit 1\n",
		"sv check a || exit 1\nsv status b\n",
		"cat <<X >/dev/null\nsv check dbus || exit 1\nX\n",
	} {
		desc, warns := convertScriptOf(t, "#!/bin/sh\n"+body+"exec /bin/true\n")
		if warned(warns) {
			t.Errorf("%v for:\n%s", warns, body)
		}
		if len(desc.Command) != 3 || desc.Command[1] != "--with-sv" || filepath.Base(desc.Command[2]) != "run" {
			t.Errorf("command %q, want the script as it is, for:\n%s", desc.Command, body)
		}
	}
}

// The interpreter may be named through env. With one that is no shell the
// check stays in the script, which has to be said.
func TestChecksAndTheInterpreter(t *testing.T) {
	const body = "\nsv check dbus >/dev/null || exit 1\nif [ -d / ]; then X=up; fi\nexec echo $X $-\n"
	for line, option := range map[string]string{
		"#!/usr/bin/env sh": "", "#! /usr/bin/env -S sh -e": "e", "#!/bin/sh": "",
	} {
		desc, warns := convertScriptOf(t, line+body)
		if warned(warns) {
			t.Errorf("%s: %v", line, warns)
		}
		out, err := exec.Command(desc.Command[0], desc.Command[1:]...).CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), "up") || !strings.Contains(string(out), option) {
			t.Errorf("%s: %q: %v, output %q", line, desc.Command, err, out)
		}
	}
	for _, line := range []string{"#!/usr/bin/env fish", "#!/usr/bin/env sh -e", "#!/usr/bin/env -S", "#!/usr/bin/python3"} {
		desc, warns := convertScriptOf(t, line+body)
		if !warned(warns) {
			t.Errorf("%s: no warning: %v", line, warns)
		}
		if slices.ContainsFunc(warns, func(w warning) bool { return strings.Contains(w.msg, "left out") }) {
			t.Errorf("%s: %v, yet the check is there", line, warns)
		}
		if !slices.Equal(desc.WaitsFor, []string{"dbus"}) {
			t.Errorf("%s: waits-for %v", line, desc.WaitsFor)
		}
	}
}

// The condition alone does not take the waits-for away: avahi checks dbus
// only if it is enabled under runit, and needs it under slinit.
func TestConditionalSvCheckStillWaits(t *testing.T) {
	desc, _ := convertScriptOf(t, "#!/bin/sh\nif [ -e /var/service/dbus ]; then\n\tsv check dbus || exit 1\nfi\nexec /bin/true\n")
	if !slices.Equal(desc.WaitsFor, []string{"dbus"}) {
		t.Errorf("waits-for %v", desc.WaitsFor)
	}
}

// Void's frr runs one script in every daemon's directory: the check of
// another daemon is in an if, and the service's own name is one of them.
// Written out as waits-for, zebra waited for itself and no frr service
// loaded.
func TestConditionalAndOwnSvCheck(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "zebra")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := "#!/bin/sh\nD=\"$(basename \"$PWD\")\"\nif [ \"$D\" = staticd ]; then\n\tsv check zebra\nelif [ \"$D\" != zebra ]; then\n\tsv check staticd\nfi\nsv check zebra || sleep 1\nsv check dbus || sleep 1\nexec /bin/true\n"
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte(run), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := convertService(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.waitsFor, []string{"dbus"}) {
		t.Errorf("waits-for %v, want dbus alone", cfg.waitsFor)
	}
}
