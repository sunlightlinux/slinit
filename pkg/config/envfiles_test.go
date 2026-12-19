package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// env-file names one file; `=` replaces what an earlier line named, as it
// always did, and `+=` adds one after it.
func TestEnvFileList(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"single", "env-file = /a\n", []string{"/a"}},
		{"replace", "env-file = /a\nenv-file = /b\n", []string{"/b"}},
		{"append", "env-file = /a\nenv-file += /b\nenv-file += /c d\n", []string{"/a", "/b", "/c d"}},
		{"append first", "env-file += /a\n", []string{"/a"}},
		{"reset", "env-file = /a\nenv-file += /b\nenv-file = /c\n", []string{"/c"}},
	} {
		d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+tc.src), "x", "x")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if strings.Join(d.EnvFiles, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%s: EnvFiles = %q, want %q", tc.name, d.EnvFiles, tc.want)
		}
	}
}

// Every EnvironmentFile= is read, in order; one used to be kept, with a
// warning for the rest. An empty assignment resets the list.
func TestSystemdEnvironmentFiles(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "systemd")
	writeUnit(t, units, "r.service", `[Service]
EnvironmentFile=-/etc/rpcbind.conf
EnvironmentFile=-/etc/default/rpcbind
EnvironmentFile=/etc/sysconfig/rpcbind
ExecStart=/usr/bin/r
`)
	writeUnit(t, units, "z.service", `[Service]
EnvironmentFile=/etc/old
EnvironmentFile=
EnvironmentFile=-/etc/new
ExecStart=/usr/bin/z
`)
	for name, want := range map[string][]string{
		"r": {"-/etc/rpcbind.conf", "-/etc/default/rpcbind", "/etc/sysconfig/rpcbind"},
		"z": {"-/etc/new"},
	} {
		cfg, warns, err := ConvertSystemdUnit(filepath.Join(units, name+".service"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(cfg.envFiles, "|") != strings.Join(want, "|") {
			t.Errorf("%s: envFiles = %q, want %q", name, cfg.envFiles, want)
		}
		for _, w := range warns {
			if strings.Contains(w.Msg, "EnvironmentFile") {
				t.Errorf("%s: unexpected warning %q", name, w.Msg)
			}
		}
		var b strings.Builder
		EmitSlinitFile(&b, cfg)
		d, err := Parse(strings.NewReader(b.String()), name, name)
		if err != nil {
			t.Fatalf("%s: written file does not parse: %v\n%s", name, err, b.String())
		}
		if strings.Join(d.EnvFiles, "|") != strings.Join(want, "|") {
			t.Errorf("%s: round trip EnvFiles = %q, want %q\n%s", name, d.EnvFiles, want, b.String())
		}
		if !d.EnvFileSystemd {
			t.Errorf("%s: the files are not read as systemd reads them\n%s", name, b.String())
		}
	}
}

func TestEnvFileFormat(t *testing.T) {
	for v, want := range map[string]bool{"plain": false, "systemd": true} {
		d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nenv-file-format = "+v+"\n"), "x", "x")
		if err != nil || d.EnvFileSystemd != want {
			t.Errorf("%s: %v, %v", v, d, err)
		}
	}
	if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nenv-file-format = yes\n"), "x", "x"); err == nil {
		t.Error("yes: accepted")
	}
}
