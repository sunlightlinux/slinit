package config

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// alert-file, log-processor and log-forward-udp are done for process
// services only; on another type they did nothing and nothing said so.
func TestLogSinksOnNonProcessTypeWarn(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		warn       bool
	}{
		{"alert", "type = scripted\ncommand = /bin/true\nlog-type = journal\nalert-file = /tmp/alerts\n", true},
		{"processor", "type = scripted\ncommand = /bin/true\nlogfile = /tmp/log\nlog-processor = /bin/cat\n", true},
		{"forward", "type = bgprocess\ncommand = /bin/true\npid-file = /tmp/pid\nlog-type = journal\nlog-forward-udp = 127.0.0.1:514\n", true},
		{"plain", "type = scripted\ncommand = /bin/true\nlog-type = journal\nlogfile = /tmp/log\n", false},
		{"process", "type = process\ncommand = /bin/true\nlogfile = /tmp/log\nalert-file = /tmp/alerts\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeServiceFile(t, dir, "svc", tc.body)
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			old := os.Stderr
			os.Stderr = w
			ss := service.NewServiceSet(&testReloadLogger{})
			loader := NewDirLoader(ss, []string{dir})
			ss.SetLoader(loader)
			_, loadErr := loader.LoadService("svc")
			os.Stderr = old
			w.Close()
			out, _ := io.ReadAll(r)
			if loadErr != nil {
				t.Fatalf("load failed: %v", loadErr)
			}
			if got := strings.Contains(string(out), "alert-file/log-processor/log-forward-udp are only supported for type = process"); got != tc.warn {
				t.Errorf("warned = %v, want %v; stderr: %q", got, tc.warn, out)
			}
		})
	}
}
