package config

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// testUserScope is a user scope over an injected environment: no test
// reads the real $HOME or $XDG_RUNTIME_DIR. The home directory exists
// (userWorkingDir only uses one that does).
func testUserScope(t *testing.T, env map[string]string) *ManagerScope {
	t.Helper()
	if env == nil {
		env = map[string]string{}
	}
	if _, ok := env["HOME"]; !ok {
		env["HOME"] = t.TempDir()
	}
	if _, ok := env["XDG_RUNTIME_DIR"]; !ok {
		env["XDG_RUNTIME_DIR"] = "/run/user/4242"
	}
	return UserManagerScope(func(k string) string { return env[k] }, UserIdentity{
		UID: 4242, GID: 4343, UserName: "alice", GroupName: "staff",
		Home: "/home/from-passwd", Shell: "/bin/zsh",
	})
}

func TestUserManagerScopeDefaults(t *testing.T) {
	s := UserManagerScope(func(k string) string {
		return map[string]string{"HOME": "/home/alice", "XDG_RUNTIME_DIR": "/run/user/4242"}[k]
	}, UserIdentity{UID: 4242, GID: 4343, UserName: "alice", GroupName: "staff", Shell: "/bin/zsh"})
	for _, c := range []struct{ name, got, want string }{
		{"runtime", s.RuntimeDir, "/run/user/4242"},
		{"state", s.StateDir, "/home/alice/.local/state"},
		{"cache", s.CacheDir, "/home/alice/.cache"},
		{"logs", s.LogsDir, "/home/alice/.local/state/log"},
		{"config", s.ConfigDir, "/home/alice/.config"},
		{"data", s.DataDir, "/home/alice/.local/share"},
		{"home", s.Home, "/home/alice"},
		{"shell", s.Shell, "/bin/zsh"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	// systemd.unit(5) "User Unit Search Path", in its order.
	want := []string{
		"/home/alice/.config/systemd/user.control",
		"/run/user/4242/systemd/user.control",
		"/home/alice/.config/systemd/user",
		"/etc/xdg/systemd/user",
		"/etc/systemd/user",
		"/run/user/4242/systemd/user",
		"/run/systemd/user",
		"/home/alice/.local/share/systemd/user",
		"/usr/local/share/systemd/user",
		"/usr/share/systemd/user",
		"/usr/local/lib/systemd/user",
		"/usr/lib/systemd/user",
	}
	if !slices.Equal(s.UnitDirs, want) {
		t.Errorf("unit dirs\n got %q\nwant %q", s.UnitDirs, want)
	}
	for _, d := range s.UnitDirs {
		if strings.Contains(d, "systemd/system") {
			t.Errorf("a user scope searches system unit dir %s", d)
		}
	}
}

// An XDG variable counts only when absolute (sd-path's from_home_dir);
// without $HOME the passwd home is used; without $XDG_RUNTIME_DIR the
// runtime root is unknown, never guessed.
func TestUserManagerScopeXDGOverrides(t *testing.T) {
	env := map[string]string{
		"XDG_CONFIG_HOME": "/cfg",
		"XDG_STATE_HOME":  "relative/state",
		"XDG_CACHE_HOME":  "/c/",
		"XDG_DATA_DIRS":   "/opt/share:rel:/usr/share",
		"XDG_CONFIG_DIRS": "/etc/xdg2",
	}
	s := UserManagerScope(func(k string) string { return env[k] }, UserIdentity{UID: 1, Home: "/home/pw"})
	if s.Home != "/home/pw" || s.ConfigDir != "/cfg" || s.StateDir != "/home/pw/.local/state" || s.CacheDir != "/c" {
		t.Errorf("scope %+v", s)
	}
	if s.RuntimeDir != "" || s.Shell != "/bin/sh" {
		t.Errorf("runtime %q shell %q", s.RuntimeDir, s.Shell)
	}
	want := []string{
		"/cfg/systemd/user.control", "/cfg/systemd/user", "/etc/xdg2/systemd/user", "/etc/systemd/user", "/run/systemd/user",
		"/home/pw/.local/share/systemd/user", "/opt/share/systemd/user", "/usr/share/systemd/user",
		"/usr/local/lib/systemd/user", "/usr/local/share/systemd/user", "/usr/lib/systemd/user",
	}
	if !slices.Equal(s.UnitDirs, want) {
		t.Errorf("unit dirs\n got %q\nwant %q", s.UnitDirs, want)
	}
}

func TestNilScopeIsSystem(t *testing.T) {
	var s *ManagerScope
	if s.IsUser() || CurrentManagerScope(false) != nil {
		t.Fatal("nil scope must be the system instance")
	}
	if !slices.Equal(s.UnitSearchPath(), DefaultSystemdDirs) {
		t.Errorf("system unit path %q", s.UnitSearchPath())
	}
	for kind, want := range map[string]string{"runtime": "/run", "state": "/var/lib", "cache": "/var/cache",
		"logs": "/var/log", "configuration": "/etc"} {
		if got := s.serviceDirRoot(kind); got != want {
			t.Errorf("%s root %q, want %q", kind, got, want)
		}
	}
}

// Modelled on pipewire.service + pipewire.socket as PipeWire ships them
// in /usr/lib/systemd/user. The socket's %t is the user's runtime dir.
const (
	pipewireService = `[Unit]
Description=PipeWire Multimedia Service
Requires=pipewire.socket
ConditionUser=!root

[Service]
LockPersonality=yes
MemoryDenyWriteExecute=yes
NoNewPrivileges=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service mincore
Type=simple
ExecStart=/usr/bin/pipewire
Restart=on-failure
Slice=session.slice

[Install]
Also=pipewire.socket
WantedBy=default.target
`
	pipewireSocket = `[Unit]
Description=PipeWire Multimedia System Sockets
ConditionUser=!root

[Socket]
Priority=6
ListenStream=%t/pipewire-0
ListenStream=%t/pipewire-0-manager

[Install]
WantedBy=sockets.target
`
	wireplumberService = `[Unit]
Description=Multimedia Service Session Manager
After=pipewire.service
BindsTo=pipewire.service

[Service]
NoNewPrivileges=yes
Type=simple
ExecStart=/usr/bin/wireplumber -p $WIREPLUMBER_PROFILE
Restart=on-failure
Environment=WIREPLUMBER_PROFILE=main
EnvironmentFile=-%E/wireplumber.env

[Install]
WantedBy=pipewire.service
`
)

func TestUserScopePipewireUnits(t *testing.T) {
	dir := t.TempDir()
	scope := testUserScope(t, nil)
	p := writeUnit(t, dir, "pipewire.service", pipewireService)
	writeUnit(t, dir, "pipewire.socket", pipewireSocket)

	_, warns, err := ConvertSystemdUnitFor(scope, p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if !sockWarned(warns, "slinitctl --user enable pipewire") {
		t.Errorf("WantedBy=default.target note does not name the user instance: %v", warns)
	}
	desc, err := systemdUnitDescription(scope, p, "pipewire", []string{dir}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/run/user/4242/pipewire-0", "/run/user/4242/pipewire-0-manager"}
	if !slices.Equal(desc.SocketPaths, want) {
		t.Errorf("socket-listen %q, want %q", desc.SocketPaths, want)
	}
	if desc.RunAs != "" {
		t.Errorf("run-as %q", desc.RunAs)
	}
	if desc.WorkingDir != scope.Home {
		t.Errorf("working-dir %q, want the home %q, as systemd's user manager runs it", desc.WorkingDir, scope.Home)
	}

	// The same unit for the system instance keeps /run, as before.
	sys, err := SystemdUnitToServiceDescription(p, "pipewire", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sys.SocketPaths, []string{"/run/pipewire-0", "/run/pipewire-0-manager"}) || sys.WorkingDir != "" {
		t.Errorf("system translation changed: %q %q", sys.SocketPaths, sys.WorkingDir)
	}
}

func TestUserScopeWireplumber(t *testing.T) {
	dir := t.TempDir()
	scope := testUserScope(t, map[string]string{"HOME": "/nonexistent-home-4242"})
	p := writeUnit(t, dir, "wireplumber.service", wireplumberService)
	cfg, _, err := ConvertSystemdUnitFor(scope, p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	out := buf.String()
	if !strings.Contains(out, "/nonexistent-home-4242/.config/wireplumber.env") {
		t.Errorf("%%E is not the user's config dir:\n%s", out)
	}
	// A home that does not exist is not made the working directory:
	// systemd lets the implied one be missing, slinit would fail the
	// start on it.
	if strings.Contains(out, "working-dir") {
		t.Errorf("working-dir set to a missing home:\n%s", out)
	}
}

// Every user specifier, in an argument, a path directive and the
// managed directories.
func TestUserScopeSpecifiers(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	scope := testUserScope(t, map[string]string{"HOME": home, "XDG_STATE_HOME": "/st"})
	p := writeUnit(t, dir, "spec.service", `[Service]
ExecStart=/usr/bin/spec %t %h %S %C %L %E %D %u %U %g %G %s %n
WorkingDirectory=%h/work
RuntimeDirectory=spec
StateDirectory=spec
`)
	desc, err := systemdUnitDescription(scope, p, "spec", []string{dir}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/spec", "/run/user/4242", home, "/st", home + "/.cache", "/st/log",
		home + "/.config", home + "/.local/share", "alice", "4242", "staff", "4343", "/bin/zsh", "spec.service"}
	if !slices.Equal(desc.Command, want) {
		t.Errorf("command\n got %q\nwant %q", desc.Command, want)
	}
	if desc.WorkingDir != home+"/work" {
		t.Errorf("working-dir %q", desc.WorkingDir)
	}

	// The system instance has its own: those of root.
	cfg, warns, err := ConvertSystemdUnitIn(p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	if !strings.Contains(buf.String(), "/usr/bin/spec /run /root /var/lib /var/cache /var/log /etc /usr/share root 0 root 0 /bin/sh spec.service") ||
		sockWarned(warns, "specifier") {
		t.Errorf("system translation:\n%s\n%v", buf.String(), warns)
	}
}

// A user specifier the instance does not know (no $XDG_RUNTIME_DIR) is
// left as written with a WARN, as an unknown one always was.
func TestUserScopeUnknownRuntimeDir(t *testing.T) {
	dir := t.TempDir()
	scope := testUserScope(t, map[string]string{"XDG_RUNTIME_DIR": ""})
	p := writeUnit(t, dir, "rt.service", "[Service]\nExecStart=/usr/bin/rt %t/sock\n")
	cfg, warns, err := ConvertSystemdUnitFor(scope, p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	if !strings.Contains(buf.String(), "%t/sock") || !sockWarned(warns, "specifier %t not expanded") {
		t.Errorf("%s\n%v", buf.String(), warns)
	}
}

func TestUserScopeUserGroup(t *testing.T) {
	scope := testUserScope(t, nil)
	conv := func(body string) (*SystemdConfig, []SystemdWarning, error) {
		dir := t.TempDir()
		return ConvertSystemdUnitFor(scope, writeUnit(t, dir, "u.service", body), []string{dir})
	}
	for _, body := range []string{
		"[Service]\nExecStart=/bin/true\nUser=alice\nGroup=staff\n",
		"[Service]\nExecStart=/bin/true\nUser=4242\n",
		"[Service]\nExecStart=/bin/true\nUser=%u\nGroup=4343\n",
		"[Service]\nExecStart=/bin/true\nGroup=staff\n",
	} {
		cfg, warns, err := conv(body)
		if err != nil {
			t.Errorf("%q: %v", body, err)
			continue
		}
		if cfg.runAs != "" || !sockWarned(warns, "run-as is left out") {
			t.Errorf("%q: run-as %q, notes %v", body, cfg.runAs, warns)
		}
	}
	for body, msg := range map[string]string{
		"[Service]\nExecStart=/bin/true\nUser=root\n":                "User=root",
		"[Service]\nExecStart=/bin/true\nUser=alice\nGroup=wheel\n":  "Group=wheel",
		"[Service]\nExecStart=/bin/true\nDynamicUser=yes\n":          "DynamicUser=yes",
		"[Service]\nExecStart=/bin/true\nGroup=0\n":                  "Group=0",
		"[Service]\nExecStart=/bin/true\nUser=bob\n[Install]\nX=y\n": "User=bob",
	} {
		if _, _, err := conv(body); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: err %v, want one naming %s", body, err, msg)
		}
	}
	// The system instance still runs as the named user.
	dir := t.TempDir()
	cfg, _, err := ConvertSystemdUnitIn(writeUnit(t, dir, "u.service", "[Service]\nExecStart=/bin/true\nUser=root\n"), nil)
	if err != nil || cfg.runAs != "root" {
		t.Errorf("system run-as %v %v", cfg, err)
	}
}

func TestUserScopeWorkingDirTilde(t *testing.T) {
	scope := testUserScope(t, nil)
	dir := t.TempDir()
	p := writeUnit(t, dir, "w.service", "[Service]\nExecStart=/bin/true\nWorkingDirectory=~\nRootDirectory=/srv/jail\n")
	cfg, _, err := ConvertSystemdUnitFor(scope, p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.workingDir != scope.Home {
		t.Errorf("WorkingDirectory=~ -> %q, want %q", cfg.workingDir, scope.Home)
	}
	p = writeUnit(t, dir, "j.service", "[Service]\nExecStart=/bin/true\nRootDirectory=/srv/jail\n")
	if cfg, _, err = ConvertSystemdUnitFor(scope, p, nil); err != nil || cfg.workingDir != "" {
		t.Errorf("a chrooted unit got the host home for working dir: %q %v", cfg.workingDir, err)
	}
}

// userScopeLoader is a DirLoader of a user instance whose system unit
// and init.d directories hold a service the user's do not.
func userScopeLoader(t *testing.T, scope *ManagerScope) (dl *DirLoader, userUnits string) {
	t.Helper()
	root := t.TempDir()
	sysUnits := filepath.Join(root, "system")
	initd := filepath.Join(root, "init.d")
	writeUnit(t, sysUnits, "sysd.service", "[Service]\nExecStart=/usr/sbin/sysd\n")
	writeUnit(t, sysUnits, "both.service", "[Service]\nExecStart=/usr/sbin/both-system\n")
	writeUnit(t, initd, "legacy", "#!/bin/sh\n### BEGIN INIT INFO\n# Provides: legacy\n### END INIT INFO\ncase \"$1\" in start) ;; stop) ;; esac\n")
	os.Chmod(filepath.Join(initd, "legacy"), 0o755)
	savedSys, savedInit := DefaultSystemdDirs, DefaultInitDDirs
	DefaultSystemdDirs, DefaultInitDDirs = []string{sysUnits}, []string{initd}
	t.Cleanup(func() { DefaultSystemdDirs, DefaultInitDDirs = savedSys, savedInit })

	userUnits = filepath.Join(root, "user")
	writeUnit(t, userUnits, "both.service", "[Service]\nExecStart=/usr/bin/both-user %t/both.sock\nRuntimeDirectory=both\n")
	if scope != nil {
		scope.UnitDirs = []string{filepath.Join(root, "missing"), userUnits}
	}
	native := filepath.Join(root, "slinit.d")
	os.MkdirAll(native, 0o755)
	dl = NewDirLoader(service.NewServiceSet(&testConsumerLogger{}), []string{native})
	dl.EnableDefaultFallbackDirs(scope)
	return dl, userUnits
}

// The bug: a user instance enabled the system unit directories, so a
// name resolved to /usr/lib/systemd/system and ran a system service
// unprivileged; and it never looked in /usr/lib/systemd/user.
func TestUserLoaderDoesNotResolveSystemUnits(t *testing.T) {
	scope := testUserScope(t, nil)
	dl, _ := userScopeLoader(t, scope)
	if !slices.Equal(dl.systemdDirs, scope.UnitDirs) || len(dl.initDirs) != 0 {
		t.Fatalf("user loader searches %q and init.d %q", dl.systemdDirs, dl.initDirs)
	}
	for _, name := range []string{"sysd", "legacy"} {
		if _, err := dl.LoadService(name); err == nil {
			t.Errorf("user instance loaded the system service %s", name)
		}
	}
	svc, err := dl.LoadService("both")
	if err != nil {
		t.Fatal(err)
	}
	if desc, _, err := dl.findAndParse("both"); err != nil ||
		!slices.Equal(desc.Command, []string{"/usr/bin/both-user", "/run/user/4242/both.sock"}) {
		t.Errorf("command %v %v: not the user unit, or not the user's %%t", desc, err)
	}
	var p process.ExecParams
	svc.Record().ApplyProcessAttrs(&p)
	if len(p.ServiceDirs) != 1 || p.ServiceDirs[0].Path != "/run/user/4242/both" {
		t.Errorf("runtime-directory %+v, want under $XDG_RUNTIME_DIR", p.ServiceDirs)
	}
}

// The system instance is unchanged: the system unit directories, the
// init.d scripts, /run.
func TestSystemLoaderUnchanged(t *testing.T) {
	dl, _ := userScopeLoader(t, nil)
	if dl.Scope() != nil || len(dl.initDirs) != 1 {
		t.Fatalf("scope %v init.d %q", dl.Scope(), dl.initDirs)
	}
	desc, _, err := dl.findAndParse("both")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(desc.Command, []string{"/usr/sbin/both-system"}) {
		t.Errorf("command %q", desc.Command)
	}
	if _, err := dl.LoadService("sysd"); err != nil {
		t.Error(err)
	}
}

// Native *-directory settings follow the scope too, and one whose root
// the user instance lacks is refused at load rather than made relative
// to slinit's working directory.
func TestUserScopeNativeServiceDirs(t *testing.T) {
	desc, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nruntime-directory = r\n"+
		"state-directory = s\ncache-directory = c\nlogs-directory = l\nconfiguration-directory = cfg\n"), "svc", "tf")
	if err != nil {
		t.Fatal(err)
	}
	home := "/home/alice"
	scope := testUserScope(t, map[string]string{"HOME": home})
	var got []string
	for _, d := range resolveServiceDirs(desc, scope) {
		got = append(got, d.Path)
	}
	want := []string{"/run/user/4242/r", home + "/.local/state/s", home + "/.cache/c", home + "/.local/state/log/l", home + "/.config/cfg"}
	if !slices.Equal(got, want) {
		t.Errorf("dirs\n got %q\nwant %q", got, want)
	}

	// Without $XDG_RUNTIME_DIR a user instance keeps the root it used
	// before 4.14.0, /run, and the description loads: refusing it at load
	// failed the boot graph of a setup that worked (an admin-made /run/r).
	noRT := testUserScope(t, map[string]string{"XDG_RUNTIME_DIR": ""})
	if dirs := resolveServiceDirs(desc, noRT); len(dirs) == 0 || dirs[0].Path != "/run/r" {
		t.Errorf("runtime-directory without $XDG_RUNTIME_DIR: %v, want /run/r", dirs)
	}
	dl := NewDirLoader(service.NewServiceSet(&testConsumerLogger{}), nil)
	dl.SetScope(noRT)
	if err := dl.validateDesc("svc", desc); err != nil {
		t.Errorf("user instance without $XDG_RUNTIME_DIR refused at load: %v", err)
	}
	dl.SetScope(nil)
	if err := dl.validateDesc("svc", desc); err != nil {
		t.Errorf("system instance: %v", err)
	}
}

// WorkingDirectory=-~: a missing home is no error, as the "-" says; it
// was dropped and the missing home written, failing the start.
func TestUserScopeWorkingDirTildeOptional(t *testing.T) {
	scope := testUserScope(t, map[string]string{"HOME": "/nonexistent/home"})
	p := writeUnit(t, t.TempDir(), "w.service", "[Service]\nExecStart=/bin/true\nWorkingDirectory=-~\n")
	cfg, _, err := ConvertSystemdUnitFor(scope, p, nil)
	if err != nil || cfg.workingDir != "" {
		t.Errorf("-~ with a missing home: %q %v, want no working-dir", cfg.workingDir, err)
	}
	present := testUserScope(t, nil)
	if cfg, _, err = ConvertSystemdUnitFor(present, p, nil); err != nil || cfg.workingDir != present.Home {
		t.Errorf("-~ with a home: %q %v, want %q", cfg.workingDir, err, present.Home)
	}
}

func TestUserOverlayDir(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/x/cfg")
	if got := UserOverlayDir(); got != "/x/cfg/slinit.conf.d" {
		t.Errorf("with XDG_CONFIG_HOME: %q", got)
	}
	t.Setenv("XDG_CONFIG_HOME", "relative/cfg") // ignored, as sd-path does
	t.Setenv("HOME", "/home/alice")
	if got := UserOverlayDir(); got != "/home/alice/.config/slinit.conf.d" {
		t.Errorf("from HOME: %q", got)
	}
}

// systemd's user manager waits for a Type=dbus unit's BusName= on the
// user's session bus. The conversion wrote bus-name alone, whose ready
// check polls the system bus, so the service was never seen ready
// there and its start timed out (27 such units on an AlmaLinux desktop:
// xdg-desktop-portal, the GVfs monitors, at-spi ...).
func TestUserScopeBusNameOnSessionBus(t *testing.T) {
	dir := t.TempDir()
	scope := testUserScope(t, nil)
	p := writeUnit(t, dir, "bn.service", "[Service]\nType=dbus\nBusName=org.example.Bn\nExecStart=/usr/bin/bn\n")
	desc, err := systemdUnitDescription(scope, p, "bn", []string{dir}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if desc.BusName != "org.example.Bn" || desc.BusNameScope != "session" {
		t.Errorf("bus-name %q, bus-name-scope %q; want org.example.Bn on session", desc.BusName, desc.BusNameScope)
	}
	// The system instance keeps the system bus.
	cfg, _, err := ConvertSystemdUnitIn(p, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	if strings.Contains(buf.String(), "bus-name-scope") {
		t.Errorf("system translation names a scope:\n%s", buf.String())
	}
}

// The system's unit directories, in systemd's order (path-lookup.c,
// lookup_paths_init).
func TestDefaultSystemdDirs(t *testing.T) {
	want := []string{"/etc/systemd/system.control", "/run/systemd/system.control",
		"/etc/systemd/system", "/run/systemd/system", "/usr/local/lib/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"}
	if !slices.Equal(DefaultSystemdDirs, want) {
		t.Errorf("DefaultSystemdDirs = %q, want %q", DefaultSystemdDirs, want)
	}
}

// systemctl set-property keeps its drop-ins in system.control, which comes
// before every other directory (systemd.unit(5)).
func TestSetPropertyDirectoriesComeFirst(t *testing.T) {
	var s *ManagerScope
	if d := s.UnitSearchPath(); len(d) < 3 || d[0] != "/etc/systemd/system.control" || d[1] != "/run/systemd/system.control" ||
		d[2] != "/etc/systemd/system" {
		t.Errorf("system unit path %q", d)
	}
	env := map[string]string{"HOME": "/home/u", "XDG_RUNTIME_DIR": "/run/user/1"}
	d := UserManagerScope(func(k string) string { return env[k] }, UserIdentity{UID: 1}).UnitDirs
	if len(d) < 3 || d[0] != "/home/u/.config/systemd/user.control" || d[1] != "/run/user/1/systemd/user.control" ||
		d[2] != "/home/u/.config/systemd/user" {
		t.Errorf("user unit path %q", d)
	}
}
