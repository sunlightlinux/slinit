package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runConverterRC runs main with args and returns stderr and whether it
// exited 0.
func runConverterRC(t *testing.T, args ...string) (string, bool) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "SLINIT_CONVERT_RUN_MAIN=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.String(), err == nil
}

// writeAcceptPair writes X.socket with Accept=yes and the template X@.service,
// as sshd.socket and sshd@.service are shipped.
func writeAcceptPair(t *testing.T, dir, name string) {
	t.Helper()
	os.WriteFile(filepath.Join(dir, name+".socket"), []byte(
		"[Socket]\nListenStream=/run/"+name+".sock\nAccept=yes\nMaxConnections=8\n"), 0o644)
	os.WriteFile(filepath.Join(dir, name+"@.service"), []byte(
		"[Service]\nExecStart=-/usr/sbin/"+name+" -i\nStandardInput=socket\n"), 0o644)
}

// An Accept=yes socket and its template convert to the service systemd's
// pair is: the template's command under socket-accept, one run per
// connection with the connection on stdin and stdout, on the socket's
// listeners, given the template, the socket, or both.
func TestConvertAcceptPair(t *testing.T) {
	const name = "slconvacc"
	for _, inputs := range [][]string{{name + "@.service"}, {name + ".socket"}, {name + "@.service", name + ".socket"}} {
		dir := t.TempDir()
		writeAcceptPair(t, dir, name)
		out := filepath.Join(dir, "out")
		args := []string{"--output-dir", out}
		for _, in := range inputs {
			args = append(args, filepath.Join(dir, in))
		}
		stderr, ok := runConverterRC(t, args...)
		if !ok {
			t.Errorf("%v: failed:\n%s", inputs, stderr)
			continue
		}
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Errorf("%v: %v\n%s", inputs, err, stderr)
			continue
		}
		got := string(b)
		for _, want := range []string{"socket-accept = yes", "socket-listen = /run/" + name + ".sock",
			"socket-max-connections = 8", "/usr/sbin/" + name + " -i"} {
			if !strings.Contains(got, want) {
				t.Errorf("%v: no %q in\n%s", inputs, want, got)
			}
		}
		if ents, _ := os.ReadDir(out); len(ents) != 1 {
			t.Errorf("%v: wrote %d files, want 1", inputs, len(ents))
		}
		if strings.Contains(stderr, "Accept=yes") {
			t.Errorf("%v: the pair still warned about Accept=yes:\n%s", inputs, stderr)
		}
	}
}

// X.service is what X loads as (systemd's and slinit's loader both take
// it over the pair), so converted with it, X.service keeps its warning
// about the Accept=yes socket, and the template is not written over it.
func TestConvertAcceptPairBesideService(t *testing.T) {
	const name = "slconvacc"
	dir := t.TempDir()
	writeAcceptPair(t, dir, name)
	svc := filepath.Join(dir, name+".service")
	os.WriteFile(svc, []byte("[Service]\nExecStart=/usr/sbin/"+name+" -D\n"), 0o644)
	out := filepath.Join(dir, "out")
	stderr, ok := runConverterRC(t, "--output-dir", out, svc, filepath.Join(dir, name+"@.service"))
	if ok {
		t.Errorf("the template was not reported:\n%s", stderr)
	}
	b, _ := os.ReadFile(filepath.Join(out, name))
	if !strings.Contains(string(b), name+" -D") || strings.Contains(string(b), "socket-accept") {
		t.Errorf("%s is not %s.service's:\n%s", name, name, b)
	}
	if !strings.Contains(stderr, name+".socket has Accept=yes, which starts an instance of "+name+"@.service per connection") {
		t.Errorf("the service lost its warning:\n%s", stderr)
	}
	if !strings.Contains(stderr, name+".service is converted as "+name+" too") {
		t.Errorf("no word on the template left out:\n%s", stderr)
	}
}

// A template with no Accept=yes socket, and a socket with no template or
// no Accept=yes, are refused as before.
func TestConvertTemplateWithoutAcceptSocket(t *testing.T) {
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "slconvnoacc@.service")
	os.WriteFile(tmpl, []byte("[Service]\nExecStart=/bin/x\n"), 0o644)
	sock := filepath.Join(dir, "slconvnoacc.socket")
	os.WriteFile(sock, []byte("[Socket]\nListenStream=/run/x\n"), 0o644)
	lone := filepath.Join(dir, "slconvlone.socket")
	os.WriteFile(lone, []byte("[Socket]\nListenStream=/run/y\nAccept=yes\n"), 0o644)
	for in, want := range map[string]string{
		tmpl: "template unit", sock: "unsupported unit type", lone: "unsupported unit type",
	} {
		stderr, ok := runConverterRC(t, "--output-dir", filepath.Join(dir, "out"), in)
		if ok || !strings.Contains(stderr, want) {
			t.Errorf("%s: ok=%v, want an error with %q:\n%s", in, ok, want, stderr)
		}
	}
}
