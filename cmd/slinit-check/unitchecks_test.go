package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// checkUser runs main as slinit-check --user NAME with home as $HOME.
func checkUser(t *testing.T, home, name string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "XDG_RUNTIME_DIR=" + filepath.Join(home, "run"),
		"SLINIT_CHECK_RUN_MAIN=1", "SLINIT_CHECK_ARGS=--user\n" + name}
	out, _ := cmd.CombinedOutput()
	return string(out)
}

// The secondary checks looked for the service in the service directories
// alone, so a systemd unit, whatever its command and paths, passed with "No
// problems found".
func TestUnitsGetTheSecondaryChecks(t *testing.T) {
	home := t.TempDir()
	units := filepath.Join(home, ".config", "systemd", "user")
	jail := filepath.Join(home, "jail")
	for _, d := range []string{units, filepath.Join(jail, "opt")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(jail, "opt", "daemon"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, unit, want string }{
		{"noexe", "[Service]\nExecStart=/nonexistent/daemon\n", `command "/nonexistent/daemon"`},
		{"nostop", "[Service]\nExecStart=/bin/sh\nExecStop=/nonexistent/stop\n", `stop-command "/nonexistent/stop"`},
		{"nopre", "[Service]\nExecStart=/bin/sh\nExecStartPre=/nonexistent/pre\n", `pre-start-command "/nonexistent/pre"`},
		{"nopost", "[Service]\nExecStart=/bin/sh\nExecStartPost=/nonexistent/post\n", `post-start-command "/nonexistent/post"`},
		{"noreload", "[Service]\nExecStart=/bin/sh\nExecReload=/nonexistent/reload\n", `reload-command "/nonexistent/reload"`},
		{"jailstop", "[Service]\nExecStart=/opt/daemon\nExecStop=/opt/daemon\nRootDirectory=" + jail + "\n", `stop-command "/opt/daemon"`},
		{"nocwd", "[Service]\nExecStart=/bin/sh\nWorkingDirectory=/nonexistent\n", `working-dir "/nonexistent"`},
		{"noenv", "[Service]\nExecStart=/bin/sh\nEnvironmentFile=/nonexistent\n", `env-file "/nonexistent"`},
		{"noref", "[Unit]\nOnFailure=nosuch.service\n[Service]\nExecStart=/bin/sh\n", `on-failure "nosuch"`},
		{"unfound", "[Service]\nExecStart=no-such-command\n", `command "no-such-command": not found in`},
		{"unknown", "[Unit]\nFoo=bar\n[Service]\nExecStart=/bin/sh\n", "1 warning(s) issued"},
		// its path is right, and it runs there and not in the jail
		{"jailedhost", "[Service]\nExecStart=/opt/daemon\nExecStop=/bin/sh\nRootDirectory=" + jail + "\n", "1 warning(s) issued"},
		// and what is right draws nothing
		{"good", "[Service]\nExecStart=/bin/sh\n", ""},
		{"bare", "[Service]\nExecStart=sh\n", ""},
		{"jailed", "[Service]\nExecStart=/opt/daemon\nRootDirectory=" + jail + "\n", ""},
		{"jailedplus", "[Service]\nExecStart=/opt/daemon\nExecStop=+/bin/sh\nRootDirectory=" + jail + "\n", ""},
		{"hooks", "[Service]\nExecStart=/bin/sh\nExecStartPre=/bin/sh\nExecReload=/bin/sh\nExecStopPost=/bin/sh\n", ""},
		{"made", "[Service]\nExecStart=/bin/sh\nRuntimeDirectory=made\nWorkingDirectory=%t/made\n", ""},
	} {
		if err := os.WriteFile(filepath.Join(units, c.name+".service"), []byte(c.unit), 0o644); err != nil {
			t.Fatal(err)
		}
		out := checkUser(t, home, c.name)
		if c.want == "" {
			if strings.Contains(out, "WARNING") || !strings.Contains(out, "No problems found") {
				t.Errorf("%s drew a warning:\n%s", c.name, out)
			}
		} else if !strings.Contains(out, c.want) || strings.Contains(out, "No problems found") {
			t.Errorf("%s: no %q in:\n%s", c.name, c.want, out)
		}
	}
}

// A native service's hooks, by type: what the type does not act on is the
// loader's to report.
func TestHostCommandsByType(t *testing.T) {
	missing := []string{"/nonexistent/x"}
	desc := config.NewServiceDescription("s")
	desc.FinishCommand, desc.ReloadCommand = missing, missing
	desc.PreStopHook, desc.HealthCheckCommand = missing, missing
	desc.ReloadPostCommand = []string{"no-slash"} // looked up by the hook itself
	for _, c := range []struct {
		typ  service.ServiceType
		want int
	}{{service.TypeProcess, 4}, {service.TypeScripted, 2}, {service.TypeBGProcess, 2}, {service.TypeInternal, 0}} {
		desc.Type = c.typ
		if got := checkHostCommands(desc, "s", "/etc/slinit.d/s"); got != c.want {
			t.Errorf("type = %s: %d warnings, want %d", c.typ, got, c.want)
		}
	}
}
