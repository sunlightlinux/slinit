package config

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A log filter that does not compile failed every start; the load says so.
// Where nothing reads the filter, the service worked and still loads.
func TestLogFilterThatDoesNotCompile(t *testing.T) {
	const logged = "logfile = /tmp/x.log\n"
	for _, c := range []struct {
		body, want string
	}{
		{logged + "log-include = (\n", "log-include"},
		{logged + "log-exclude = (\n", "log-exclude"},
		{logged + "log-select = +(\n", "log-select"},
		{"log-type = journal\nlog-include = (\n", "log-include"},
		{logged + "log-include = ^ok$\nlog-exclude = [0-9]+\n", ""},
		{logged + "log-select = -* +ok\n", ""},
		{"log-type = buffer\nlog-include = (\n", ""},
		{"log-include = (\n", ""},
	} {
		dir := t.TempDir()
		writeServiceFile(t, dir, "svc", "type = process\ncommand = /bin/true\n"+c.body)
		ss := service.NewServiceSet(&testReloadLogger{})
		loader := NewDirLoader(ss, []string{dir})
		ss.SetLoader(loader)
		_, err := loader.LoadService("svc")
		if c.want == "" && err != nil {
			t.Errorf("%q: %v", c.body, err)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), "invalid "+c.want)) {
			t.Errorf("%q: error %v, want one about %s", c.body, err, c.want)
		}
	}
}
