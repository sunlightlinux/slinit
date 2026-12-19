package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

func TestBlockedByNoExec(t *testing.T) {
	cases := []struct {
		p      string
		no, ex []string
		want   bool
	}{
		{"/usr/bin/x", []string{"/"}, []string{"/usr/bin"}, false},
		{"/usr/lib/ld.so", []string{"/"}, []string{"/usr/bin"}, true},
		{"/srv/a/no/x", []string{"/srv/a/no"}, []string{"/srv/a"}, true},
		{"/srv/a/x", []string{"/srv/a/no"}, []string{"/srv/a"}, false},
		{"/opt/x", []string{"/opt"}, []string{"/opt"}, true},
		{"/optional/x", []string{"/opt"}, nil, false},
	}
	for _, c := range cases {
		if got := blockedByNoExec(c.p, c.no, c.ex); got != c.want {
			t.Errorf("%s no=%v exec=%v: %v, want %v", c.p, c.no, c.ex, got, c.want)
		}
	}
}

// A script whose interpreter sits under a no-exec path is flagged; the
// same with the interpreter's directory in exec-paths is not.
func TestCheckNoExecScriptInterpreter(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	lib := filepath.Join(dir, "lib")
	os.MkdirAll(bin, 0o755)
	os.MkdirAll(lib, 0o755)
	interp := filepath.Join(lib, "interp")
	os.WriteFile(interp, []byte("x"), 0o755)
	script := filepath.Join(bin, "svc")
	os.WriteFile(script, []byte("#!"+interp+" -e\n"), 0o755)

	d := &config.ServiceDescription{Command: []string{script}, NoExecPaths: []string{"-" + dir}, ExecPaths: []string{"-" + bin}}
	if got := checkNoExec(d, "t"); got != 1 {
		t.Errorf("interpreter under no-exec: %d warnings, want 1", got)
	}
	d.ExecPaths = []string{bin, lib}
	if got := checkNoExec(d, "t"); got != 0 {
		t.Errorf("interpreter in exec-paths: %d warnings, want 0", got)
	}
	d.ExecPaths = nil
	if got := checkNoExec(d, "t"); got != 1 {
		t.Errorf("command itself under no-exec: %d warnings, want 1", got)
	}
	// /bin/sh's own loader, on the real system: under no-exec / with only
	// /usr/bin allowed, it is flagged whenever it is dynamically linked.
	if interpreterOf("/bin/sh") != "" {
		d := &config.ServiceDescription{Command: []string{"/bin/sh"}, NoExecPaths: []string{"/"}, ExecPaths: []string{"/bin", "/usr/bin"}}
		if got := checkNoExec(d, "t"); got == 0 {
			t.Error("a dynamic /bin/sh with its loader under no-exec was not flagged")
		}
	}
}

func TestCheckNoExecSocketInNetns(t *testing.T) {
	d := &config.ServiceDescription{Command: []string{"/bin/true"},
		NetworkNamespacePath: "/run/netns/x", SocketPaths: []string{"/run/x.sock"}}
	if got := checkNetnsSockets(d, "t"); got != 1 {
		t.Errorf("socket-listen with a netns path: %d warnings, want 1", got)
	}
}

// A symlinked loader path (/lib64 -> usr/lib on a merged /usr) is
// judged where it resolves, as the kernel judges it.
func TestCheckNoExecResolvesSymlinks(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "usr", "lib")
	os.MkdirAll(lib, 0o755)
	os.WriteFile(filepath.Join(lib, "ld.so"), []byte("x"), 0o755)
	os.Symlink("usr/lib", filepath.Join(dir, "lib64"))
	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	script := filepath.Join(bin, "svc")
	os.WriteFile(script, []byte("#!"+filepath.Join(dir, "lib64", "ld.so")+"\n"), 0o755)
	d := &config.ServiceDescription{Command: []string{script}, NoExecPaths: []string{dir}, ExecPaths: []string{bin, lib}}
	if got := checkNoExec(d, "t"); got != 0 {
		t.Errorf("a loader reached through a symlink into an exec path: %d warnings, want 0", got)
	}
}

// A library is mapped executable, so one left under no-exec-paths stops
// the program though its loader is allowed; and the program env runs
// for a #!/usr/bin/env script is checked as well.
func TestCheckNoExecLibrariesAndEnv(t *testing.T) {
	loader := interpreterOf("/usr/bin/true")
	if loader == "" {
		t.Skip("/usr/bin/true is not a dynamic ELF here")
	}
	d := &config.ServiceDescription{Command: []string{"/usr/bin/true"}, NoExecPaths: []string{"/usr", "/lib", "/lib64"},
		ExecPaths: []string{"/usr/bin", loader}}
	if got := checkNoExec(d, "t"); got == 0 {
		t.Error("libc under no-exec-paths was not flagged")
	}
	if lookPathDefault("env") == "" {
		return
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "app")
	os.WriteFile(script, []byte("#!/usr/bin/env -S sh -e\necho\n"), 0o755)
	sh := lookPathDefault("sh")
	d = &config.ServiceDescription{Command: []string{script}, NoExecPaths: []string{filepath.Dir(sh)},
		ExecPaths: []string{"/usr/bin/env"}}
	if filepath.Dir(sh) != "/usr/bin" {
		d.ExecPaths = append(d.ExecPaths, "/usr/bin")
	}
	if got := checkNoExec(d, "t"); got == 0 {
		t.Errorf("the program env runs (%s) under no-exec-paths was not flagged", sh)
	}
}
