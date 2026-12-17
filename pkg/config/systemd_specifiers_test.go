package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/hostname"
)

// The specifiers of the system manager itself and of the host: a service
// used to be started with the bare "%H" or "%d/key" for an argument.
func TestSystemdSystemSpecifiers(t *testing.T) {
	d := t.TempDir()
	tmp := filepath.Join(d, "tmp")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(e, "")
	}
	for p, c := range map[*string]string{
		&hostname.MachineIDPath:   "0123456789abcdef0123456789abcdef\n",
		&hostname.BootIDPath:      "01234567-89ab-cdef-0123-456789abcdef\n",
		&hostname.MachineInfoPath: "PRETTY_HOSTNAME=\"My Host\"\n",
		&osReleasePaths[0]:        "ID=\"sun\"\nVERSION_ID=1.5\n",
	} {
		old, f := *p, filepath.Join(d, strings.ReplaceAll(c[:8], " ", ""))
		t.Cleanup(func() { *p = old })
		if err := os.WriteFile(f, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
		*p = f
	}
	u := writeUnit(t, d, "sp.service", "[Service]\nUser=nobody\n"+
		"ExecStart=/bin/sp %h %u %U %g %G %s %D %d/key %T %V %m %b %q %o %w [%W] %H %r\n")
	desc, err := systemdUnitDescription(nil, u, "sp", []string{d})
	if err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	want := []string{"/bin/sp", "/root", "root", "0", "root", "0", "/bin/sh", "/usr/share", "/run/credentials/sp/key",
		"/tmp", "/var/tmp", "0123456789abcdef0123456789abcdef", "0123456789abcdef0123456789abcdef", "My Host", "sun", "1.5", "[]", host, "%r"}
	if host == "localhost" || host == "(none)" {
		want[len(want)-2] = desc.Command[len(want)-2] // the static name
	}
	if !slices.Equal(desc.Command, want) {
		t.Errorf("command\n got %q\nwant %q", desc.Command, want)
	}

	// $TMPDIR of the manager counts; a converted file does not have it,
	// nor the names of this host.
	t.Setenv("TMPDIR", tmp)
	desc, err = systemdUnitDescription(nil, u, "sp", []string{d})
	if err != nil || desc.Command[9] != tmp || desc.Command[10] != tmp {
		t.Errorf("with TMPDIR: %v, %v", desc, err)
	}
	cfg, warns, err := ConvertSystemdUnitIn(u, []string{d})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cfg.command, "/run/credentials/sp/key /tmp /var/tmp %m %b %q %o %w [%W] %H %r") ||
		!sockWarned(warns, "%H") {
		t.Errorf("converted: %s\n%v", cfg.command, warns)
	}
}

func TestSystemdNameSpecifiers(t *testing.T) {
	d := t.TempDir()
	u := writeUnit(t, d, `srv-my\x2dapp.service`, "[Service]\nExecStart=/bin/x %P %j %J %f [%I] %y %Y\n")
	desc, err := systemdUnitDescription(nil, u, `srv-my\x2dapp`, []string{d})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/bin/x", "srv/my-app", `my\x2dapp`, "my-app", "/srv/my-app", "[]", u, d}; !slices.Equal(desc.Command, want) {
		t.Errorf("command %q, want %q", desc.Command, want)
	}
}

// What systemd logs and skips in a line does not take the rest of the
// unit with it: RestartSec=x failed the whole unit, and a broken quote
// dropped the variables before it.
func TestSystemdBadValuesSkipped(t *testing.T) {
	desc, warns := convertWarns(t, `[Service]
ExecStart=/bin/true
Environment=A=1 "B=2 3" C="open
RestartSec=2
RestartSec=soon
RestartSec=
`)
	if want := []string{"A=1", "B=2 3"}; !slices.Equal(desc.Environment, want) {
		t.Errorf("environment %q, want %q", desc.Environment, want)
	}
	if desc.RestartDelay != 2*time.Second {
		t.Errorf("restart-delay %v, want 2s", desc.RestartDelay)
	}
	if !sockWarned(warns, "RestartSec=soon") || !sockWarned(warns, "Environment=") {
		t.Errorf("no warning: %v", warns)
	}
}
