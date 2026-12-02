package config

import (
	"slices"
	"strings"
	"testing"
)

// PermissionsStartOnly=yes runs every control command as root and
// outside the sandbox, as "+" does; ExecStart= keeps User=. It used to be
// reported as a gap and dropped, so lvm2-lvmpolld, mariadb and multipathd
// ran their pre-start commands as the unprivileged user. It applies to
// Exec*= lines above it too, and in a drop-in.
func TestPermissionsStartOnly(t *testing.T) {
	has := func(emitted []string, line string) bool { return slices.Contains(emitted, line) }

	emitted, warns, _ := lcConvert(t, "User=nobody\n"+
		"ExecStartPre=/usr/bin/prep\n"+
		"ExecStartPost=/usr/bin/post\n"+
		"ExecStop=/usr/bin/halt-it\n"+
		"ExecReload=/usr/bin/reload-it\n"+
		"PermissionsStartOnly=yes\n")
	for _, want := range []string{
		"command = /usr/bin/lc",
		"pre-start-command = +/usr/bin/prep",
		"post-start-command = +/usr/bin/post",
		"stop-command = +/usr/bin/halt-it",
		"reload-command = +/usr/bin/reload-it",
	} {
		if !has(emitted, want) {
			t.Errorf("missing %q in:\n%s", want, strings.Join(emitted, "\n"))
		}
	}
	if lcWarned(warns, "WARN", "PermissionsStartOnly") {
		t.Errorf("still reported as a gap: %v", warns)
	}
	if !lcWarned(warns, "NOTE", "PermissionsStartOnly=yes", `slinit's "+"`) {
		t.Errorf("no note says what PermissionsStartOnly did: %v", warns)
	}

	// Off, or reset by an empty assignment: the commands keep User=.
	for _, lines := range []string{
		"User=nobody\nExecStartPre=/usr/bin/prep\n",
		"User=nobody\nPermissionsStartOnly=yes\nPermissionsStartOnly=\nExecStartPre=/usr/bin/prep\n",
		"User=nobody\nPermissionsStartOnly=no\nExecStartPre=/usr/bin/prep\n",
	} {
		emitted, _, _ := lcConvert(t, lines)
		if !has(emitted, "pre-start-command = /usr/bin/prep") {
			t.Errorf("%q: pre-start-command changed:\n%s", lines, strings.Join(emitted, "\n"))
		}
	}
}
