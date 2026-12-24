package process

import (
	"path/filepath"
	"strings"
	"testing"
)

// A start that goes ahead without its terminal, or without its cgroup,
// says so where the service's owner reads it, not on slinit's stderr.
func TestStartSaysWhatIsNotApplied(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such")
	defer func(d string) { consoleDevice = d }(consoleDevice)
	consoleDevice = missing + "-console"
	for _, tc := range []struct {
		name string
		set  func(*ExecParams)
		want []string
	}{
		{"tty-path", func(p *ExecParams) { p.TTYPath = missing }, []string{"tty-path cannot be used", missing}},
		{"console", func(p *ExecParams) { p.OnConsole = true }, []string{"the console cannot be used", consoleDevice}},
		{"cgroup", func(p *ExecParams) {
			p.CgroupPath = missing
			p.CgroupSettings = []CgroupSetting{{File: "pids.max", Value: "5"}}
		}, []string{"started without", "cgroup-settings: ", "cgroup(" + missing + ")"}},
	} {
		for _, sink := range []string{"NotApplied", "Warn"} {
			t.Run(tc.name+"/"+sink, func(t *testing.T) {
				var got []string
				note := func(m string) { got = append(got, m) }
				p := ExecParams{Command: []string{"/bin/sleep", "0.01"}}
				if sink == "Warn" {
					p.Warn = note
				} else {
					p.NotApplied = note
					p.Warn = func(m string) { t.Errorf("Warn got %q", m) }
				}
				tc.set(&p)
				_, ch, err := StartProcess(p)
				if err != nil {
					t.Fatalf("the start failed: %v", err)
				}
				<-ch
				if len(got) != 1 {
					t.Fatalf("messages: %q, want one", got)
				}
				for _, w := range tc.want {
					if !strings.Contains(got[0], w) {
						t.Errorf("%q does not name %q", got[0], w)
					}
				}
			})
		}
	}
}

// The text of a refusal is the same at each start: the service's log is
// kept from repeating it by that.
func TestNotAppliedTextHasNoPid(t *testing.T) {
	bad := 5000 // out of range, for root too
	var got []string
	for range 2 {
		_, ch, err := StartProcess(ExecParams{
			Command:     []string{"/bin/sleep", "0.2"},
			OOMScoreAdj: &bad,
			NotApplied:  func(m string) { got = append(got, m) },
		})
		if err != nil {
			t.Fatal(err)
		}
		<-ch
	}
	if len(got) != 2 || got[0] != got[1] || !strings.Contains(got[0], "oom_score_adj(5000)") {
		t.Errorf("messages: %q, want the same one twice", got)
	}
}
