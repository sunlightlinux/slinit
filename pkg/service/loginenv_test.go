package service

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

var testPasswd = passwdEntry{name: "znc", home: "/var/lib/znc", shell: "/bin/false"}

func fakeLookup(uid uint32) (passwdEntry, error) {
	if uid == 4242 {
		return testPasswd, nil
	}
	return passwdEntry{}, errors.New("no such uid")
}

// stubPasswd makes lookupPasswd know only uid 4242.
func stubPasswd(t *testing.T) {
	t.Helper()
	old := lookupPasswd
	lookupPasswd = func(uid uint32, _ string) (passwdEntry, error) { return fakeLookup(uid) }
	t.Cleanup(func() { lookupPasswd = old })
}

// envValue is what a process given env sees for name: os/exec keeps
// the last of a name.
func envValue(env []string, name string) (string, bool) {
	val, ok := "", false
	for _, kv := range env {
		if k, v, _ := strings.Cut(kv, "="); k == name {
			val, ok = v, true
		}
	}
	return val, ok
}

func TestDefaultEnvRunAsUserGetsPasswdVars(t *testing.T) {
	got := defaultEnv([]string{"FOO=bar"}, 4242, true, nil, fakeLookup)
	for name, want := range map[string]string{
		"HOME": "/var/lib/znc", "USER": "znc", "LOGNAME": "znc", "SHELL": "/bin/false", "FOO": "bar",
	} {
		if v, _ := envValue(got, name); v != want {
			t.Errorf("%s = %q, want %q (env %q)", name, v, want, got)
		}
	}
	if _, ok := envValue(got, "PATH"); ok {
		t.Errorf("PATH added although slinit's own environment has one: %q", got)
	}
}

// Every variable the service sets beats the defaults, whatever set it.
func TestDefaultEnvServiceVariablesWin(t *testing.T) {
	env := []string{"HOME=/srv/own", "USER=other", "SHELL=/bin/sh", "PATH=/opt/bin"}
	got := defaultEnv(env, 4242, false, nil, fakeLookup)
	for name, want := range map[string]string{
		"HOME": "/srv/own", "USER": "other", "LOGNAME": "znc", "SHELL": "/bin/sh", "PATH": "/opt/bin",
	} {
		if v, _ := envValue(got, name); v != want {
			t.Errorf("%s = %q, want %q (env %q)", name, v, want, got)
		}
	}
	if strings.Join(env, " ") != "HOME=/srv/own USER=other SHELL=/bin/sh PATH=/opt/bin" {
		t.Errorf("the caller's slice was modified: %q", env)
	}
}

func TestDefaultEnvNoRunAsLeavesHomeInherited(t *testing.T) {
	env := []string{"FOO=bar"}
	got := defaultEnv(env, 0, true, nil, func(uint32) (passwdEntry, error) {
		t.Fatal("looked up a passwd entry for a service without run-as")
		return passwdEntry{}, nil
	})
	if strings.Join(got, " ") != "FOO=bar" {
		t.Errorf("env = %q, want it unchanged", got)
	}
}

func TestDefaultEnvMissingPathGetsDefault(t *testing.T) {
	for _, uid := range []uint32{0, 4242} {
		got := defaultEnv(nil, uid, false, nil, fakeLookup)
		if v, _ := envValue(got, "PATH"); v != defaultServicePath {
			t.Errorf("uid %d: PATH = %q, want %q", uid, v, defaultServicePath)
		}
	}
}

func TestDefaultEnvPresentPathUntouched(t *testing.T) {
	// In the service's own variables...
	got := defaultEnv([]string{"PATH=/x"}, 0, false, nil, fakeLookup)
	if strings.Join(got, " ") != "PATH=/x" {
		t.Errorf("env = %q, want PATH=/x alone", got)
	}
	// ...or inherited from slinit.
	if got := defaultEnv(nil, 0, true, nil, fakeLookup); len(got) != 0 {
		t.Errorf("env = %q, want nothing added", got)
	}
}

func TestDefaultEnvLookupFailureLeavesEnvUnchanged(t *testing.T) {
	env := []string{"FOO=bar"}
	got := defaultEnv(env, 777, true, nil, fakeLookup)
	if strings.Join(got, " ") != "FOO=bar" {
		t.Errorf("env = %q, want it unchanged", got)
	}
}

func TestDefaultEnvHonoursUnsetEnvironment(t *testing.T) {
	got := defaultEnv(nil, 4242, false, []string{"HOME", "PATH"}, fakeLookup)
	if _, ok := envValue(got, "HOME"); ok {
		t.Errorf("unset-environment = HOME, but HOME was added: %q", got)
	}
	if _, ok := envValue(got, "PATH"); ok {
		t.Errorf("unset-environment = PATH, but PATH was added: %q", got)
	}
	if v, _ := envValue(got, "USER"); v != "znc" {
		t.Errorf("USER = %q, want znc", v)
	}
}

func TestFindPasswdEntry(t *testing.T) {
	const passwd = "root:x:0:0:root:/root:/bin/bash\n" +
		"broken:line\n" +
		"#old:x:4242:4242:Old:/home/old:/bin/sh\n" +
		"+nis:x:4242:4242::/home/nis:/bin/sh\n" +
		"-nis:x:4242:4242::/home/nis:/bin/sh\n" +
		"znc:x:4242:4242:ZNC:/var/lib/znc:/sbin/nologin\n"
	pw, err := findPasswdEntry(bufio.NewScanner(strings.NewReader(passwd)), 4242, "")
	if err != nil || pw != (passwdEntry{name: "znc", home: "/var/lib/znc", shell: "/sbin/nologin"}) {
		t.Errorf("findPasswdEntry(4242) = %+v, %v", pw, err)
	}
	if _, err := findPasswdEntry(bufio.NewScanner(strings.NewReader(passwd)), 5, ""); err == nil {
		t.Error("findPasswdEntry(5) found an entry that is not there")
	}
}

// The whole environment a hook of a run-as service gets: the run-as
// user's HOME beats slinit's own HOME=/, and the service's own settings
// (environment, env-file, env-dir, setenv) beat the defaults.
func TestHookEnvRunAsDefaultsAndPrecedence(t *testing.T) {
	stubPasswd(t)
	t.Setenv("HOME", "/")
	t.Setenv("PATH", "/usr/bin:/bin")
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	if err := os.WriteFile(envFile, []byte("USER=from-file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	envDir := filepath.Join(dir, "envdir")
	if err := os.Mkdir(envDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, "SHELL"), []byte("/bin/from-dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	set, _ := newTestSet()
	p := NewProcessService(set, "p")
	p.SetRunAs(4242, 4242)

	got := p.hookCmdEnv()
	for name, want := range map[string]string{
		"HOME": "/var/lib/znc", "USER": "znc", "LOGNAME": "znc", "SHELL": "/bin/false", "PATH": "/usr/bin:/bin",
	} {
		if v, _ := envValue(got, name); v != want {
			t.Errorf("defaults only: %s = %q, want %q", name, v, want)
		}
	}

	p.Record().SetInlineEnv([]string{"HOME=/srv/inline"})
	p.SetEnvFile(envFile)
	p.SetEnvDir(envDir)
	p.Record().SetEnvVar("LOGNAME", "from-setenv")
	got = p.hookCmdEnv()
	for name, want := range map[string]string{
		"HOME": "/srv/inline", "USER": "from-file", "LOGNAME": "from-setenv", "SHELL": "/bin/from-dir",
	} {
		if v, _ := envValue(got, name); v != want {
			t.Errorf("service-set: %s = %q, want %q", name, v, want)
		}
	}
}

// The service's process gets the same defaults (ApplyProcessAttrs), and
// a service without run-as keeps slinit's HOME.
func TestProcessParamsRunAsDefaults(t *testing.T) {
	stubPasswd(t)
	t.Setenv("HOME", "/")
	t.Setenv("PATH", "/usr/bin:/bin")
	set, _ := newTestSet()
	p := NewProcessService(set, "p")

	params := process.ExecParams{RunAsUID: 4242}
	p.Record().ApplyProcessAttrs(&params)
	full := process.InheritedEnv(params.Env, params.InheritEnv)
	if v, _ := envValue(full, "HOME"); v != "/var/lib/znc" {
		t.Errorf("run-as: HOME = %q, want /var/lib/znc", v)
	}

	params = process.ExecParams{}
	p.Record().ApplyProcessAttrs(&params)
	full = process.InheritedEnv(params.Env, params.InheritEnv)
	if v, _ := envValue(full, "HOME"); v != "/" {
		t.Errorf("no run-as: HOME = %q, want slinit's own /", v)
	}
}

// With no PATH anywhere, a service gets systemd's default. The
// inherited PATH is filtered out rather than unset, so goroutines of
// other tests still find their programs.
func TestRecordDefaultPathWhenInheritedFilteredOut(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	set, _ := newTestSet()
	p := NewProcessService(set, "p")
	dropAll := func(string) bool { return false }
	if v, _ := envValue(p.Record().withDefaultEnv(nil, 0, dropAll), "PATH"); v != defaultServicePath {
		t.Errorf("PATH = %q, want %q", v, defaultServicePath)
	}
	if got := p.Record().withDefaultEnv(nil, 0, nil); len(got) != 0 {
		t.Errorf("inherited PATH kept: env = %q, want nothing added", got)
	}
}

// The service is told its directories as systemd tells them, in the process
// and in its hooks alike; what the service sets itself wins.
func TestServiceDirectoriesInTheEnvironment(t *testing.T) {
	set, _ := newTestSet()
	p := NewProcessService(set, "dirs")
	p.Record().SetServiceDirs([]process.ServiceDir{
		{Kind: "runtime", Path: "/run/b"}, {Kind: "runtime", Path: "/run/a/x"}, {Kind: "state", Path: "/var/lib/a"},
		{Kind: "cache", Path: "/var/cache/a"}, {Kind: "logs", Path: "/var/log/a"}, {Kind: "configuration", Path: "/etc/a"},
	}, 0)
	p.Record().SetUnsetEnvironment([]string{"LOGS_DIRECTORY"})
	params := process.ExecParams{Env: []string{"STATE_DIRECTORY=/mine"}}
	p.Record().ApplyProcessAttrs(&params)
	for from, env := range map[string][]string{
		"process": params.Env, "hook": p.Record().withInheritedEnv([]string{"STATE_DIRECTORY=/mine"}),
	} {
		for name, want := range map[string]string{
			"RUNTIME_DIRECTORY": "/run/a/x:/run/b", "STATE_DIRECTORY": "/mine", "CACHE_DIRECTORY": "/var/cache/a",
			"LOGS_DIRECTORY": "", "CONFIGURATION_DIRECTORY": "/etc/a",
		} {
			if v, _ := envValue(env, name); v != want {
				t.Errorf("%s: %s = %q, want %q", from, name, v, want)
			}
		}
	}
	if got := serviceDirEnv([]string{"A=b"}, nil, nil); len(got) != 1 {
		t.Errorf("no directories: %q", got)
	}
}
