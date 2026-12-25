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
	desc, err := systemdUnitDescription(nil, u, "sp", []string{d}, nil, nil)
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
	desc, err = systemdUnitDescription(nil, u, "sp", []string{d}, nil, nil)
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
	desc, err := systemdUnitDescription(nil, u, `srv-my\x2dapp`, []string{d}, nil, nil)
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

// A value with a line break, from os-release here, would be settings of
// its own in the text slinit reads: it is not used, and a line that
// confines the service refuses the unit.
func TestSystemdSpecifierLineBreak(t *testing.T) {
	d := t.TempDir()
	rel := filepath.Join(d, "rel")
	if err := os.WriteFile(rel, []byte("BUILD_ID=\"1\nrun-as = nobody\npre-start-command = /bin/evil\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := osReleasePaths[0]
	osReleasePaths[0] = rel
	t.Cleanup(func() { osReleasePaths[0] = old })
	load := func(line string) (*ServiceDescription, string, error) {
		var warns strings.Builder
		prev := OnSystemdUnitWarning
		OnSystemdUnitWarning = func(_, _, level, msg string) { warns.WriteString(level + " " + msg + "\n") }
		defer func() { OnSystemdUnitWarning = prev }()
		u := writeUnit(t, d, "sp.service", "[Service]\nExecStart=/bin/true\n"+line)
		desc, err := systemdUnitDescription(nil, u, "sp", []string{d}, nil, nil)
		return desc, warns.String(), err
	}
	for _, line := range []string{"[Unit]\nDescription=x %B\n", "WorkingDirectory=/x/%B\n", "EnvironmentFile=-/x/%B\n",
		"StandardOutput=file:/x/%B\n", "RuntimeDirectory=x%B\n", "Environment=A=%B\n", "ExecStartPre=/bin/true %B\n",
		"SyslogIdentifier=%B\n", "LogExtraFields=A=%B\n"} {
		desc, warns, err := load(line)
		if err != nil {
			t.Errorf("%q: %v", line, err)
			continue
		}
		if desc.RunAs != "" || strings.Contains(strings.Join(desc.PreStartCommand, " "), "evil") {
			t.Errorf("%q: run-as %q, pre-start-command %q from the value of %%B", line, desc.RunAs, desc.PreStartCommand)
		}
		if !strings.Contains(warns, "WARN") || !strings.Contains(warns, "the value of %B has a control character") {
			t.Errorf("%q: warnings %q", line, warns)
		}
	}
	for _, line := range []string{"User=%B\n", "Group=%B\n", "RootDirectory=/x/%B\n", "ReadOnlyPaths=/x/%B\n", "InaccessiblePaths=/x/%B\n",
		"InaccessibleDirectories=/x/%B\n", "NoExecPaths=/x/%B\n", "BindReadOnlyPaths=/x/%B\n", "TemporaryFileSystem=/x/%B\n",
		"NetworkNamespacePath=/x/%B\n", "AppArmorProfile=%B\n", "[Unit]\nAssertPathExists=/x/%B\n"} {
		if _, _, err := load(line); err == nil || strings.Contains(err.Error(), "cannot load") {
			t.Errorf("%q: %v, want the unit refused for its value", line, err)
		}
	}
}

// The same from a name: %P and %I turn \x0a into a line break, and a file
// name can hold one.
func TestSystemdNameLineBreak(t *testing.T) {
	d := t.TempDir()
	emit := func(name, unit string) (string, error) {
		cfg, _, err := ConvertSystemdUnit(writeUnit(t, d, name, unit))
		if err != nil {
			return "", err
		}
		var b strings.Builder
		EmitSlinitFile(&b, cfg)
		return b.String(), nil
	}
	out, err := emit(`a\x0arun\x2das\x20\x3d\x20nobody.service`, "[Unit]\nDescription=%P\n[Service]\nExecStart=/bin/true\n")
	if err != nil || strings.Contains(out, "\nrun-as") {
		t.Errorf("%v, converted:\n%s", err, out)
	}
	// In the comment with the path, and in socket-fdname, which is the
	// name of the socket unit.
	out, err = emit("b\nrun-as = nobody.service", "[Service]\nExecStart=/bin/true\n")
	if err != nil || strings.Contains(out, "\nrun-as") {
		t.Errorf("%v, converted:\n%s", err, out)
	}
	writeUnit(t, d, "c\nrun-as = nobody.socket", "[Socket]\nListenStream=/run/c\n")
	if out, err = emit("c\nrun-as = nobody.service", "[Service]\nExecStart=/bin/true\n"); err == nil {
		t.Errorf("a name with a line break in socket-fdname was converted:\n%s", out)
	}
}

// In a template for Accept=yes %I and %f are the connection's, which
// slinit does not have: they were read as an empty instance in silence.
func TestSystemdAcceptTemplateSpecifiers(t *testing.T) {
	d := t.TempDir()
	u := writeUnit(t, d, "echo@.service", "[Service]\nExecStart=/bin/echo %I %f %P\n")
	cfg, warns, err := ConvertSystemdAcceptUnitIn(u, "echo", []string{d})
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	EmitSlinitFile(&out, cfg)
	if !strings.Contains(out.String(), "/bin/echo %I %f echo\n") {
		t.Errorf("converted to\n%s", out.String())
	}
	if !sockWarned(warns, "%I") || !sockWarned(warns, "%f") {
		t.Errorf("warnings %v", warns)
	}
	// In its socket unit they are about that unit.
	writeUnit(t, d, "echo.socket", "[Socket]\nAccept=yes\nListenStream=/run/e%I%f\n")
	writeUnit(t, d, "echo@.service", "[Service]\nExecStart=/bin/echo\nStandardInput=socket\n")
	cfg, _, err = ConvertSystemdAcceptUnitIn(u, "echo", []string{d})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := cfg.hasMapped("socket-listen"); v != "/run/e/echo" {
		t.Errorf("socket-listen %q", v)
	}
}

// A template the loader reads is read on the host that runs it, so %H has
// a value, as in any other unit it loads.
func TestSystemdAcceptTemplateHostSpecifiers(t *testing.T) {
	d := t.TempDir()
	host, ok := hostSpecifier(&SystemdConfig{live: true}, 'H')
	if !ok {
		t.Skip("no host name")
	}
	u := writeUnit(t, d, "echo@.service", "[Service]\nExecStart=/bin/echo %H\n")
	desc, err := systemdAcceptDescription(nil, u, "echo", []string{d}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(desc.Command, []string{"/bin/echo", host}) {
		t.Errorf("command %q, want the host name %q", desc.Command, host)
	}
}
