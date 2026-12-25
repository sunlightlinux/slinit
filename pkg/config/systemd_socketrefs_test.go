package config

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A converted file names no service for a socket unit that has none of its
// name, one of its own or another service's: slinit would not load it.
func TestConvertedSocketRefsLoad(t *testing.T) {
	const svc = "[Service]\nExecStart=/bin/true\n"
	for _, c := range []struct {
		name, unit string
		deps       []string // of the converted file
		note       string
	}{
		{"own, in Sockets=", "[Unit]\nAfter=app.socket app-log.socket\n[Service]\nSockets=app.socket app-log.socket\n", nil, "app-log.socket is read as a socket of this service"},
		{"own, required", "[Unit]\nRequires=app-log.socket\n[Service]\nSockets=app.socket app-log.socket\n", nil, "app-log.socket is read as a socket of this service"},
		{"own, not read", "[Unit]\nAfter=app-audit.socket\n", nil, "after: app-audit.socket left out: it is a socket of this service"},
		{"another's", "[Unit]\nWants=dev-kernel.socket\nAfter=dev-kernel.socket\n", nil,
			"after: and waits-for: dev-kernel.socket left out: it is a socket of dev, which opens it"},
		{"another's, wanted before", "[Unit]\nWants=dev-kernel.socket\nBefore=dev-kernel.socket\n", nil, "before: and wants: dev-kernel.socket left out"},
		{"another's, required", "[Unit]\nRequires=dev-kernel.socket\n", []string{"dev"}, ""},
		{"nobody's", "[Unit]\nAfter=syslog.socket\n", nil, "after: syslog.socket left out: there is no syslog.service; if slinit has a service syslog, name it"},
		{"of a service that is not there", "[Unit]\nAfter=gone.socket\n", nil, "after: gone.socket left out: there is no gone.service; if slinit has a service gone, name it"},
		{"masked", "[Unit]\nAfter=off.socket\n", nil, "after: off.socket left out"},
		{"one of a pair with Accept=yes", "[Unit]\nWants=acc.socket\nAfter=acc.socket\n", []string{"acc", "acc"}, ""},
		{"its service is named too", "[Unit]\nAfter=syslog.service syslog.socket\n", []string{"syslog", "syslog"}, ""},
		{"its service is named in the other line", "[Unit]\nWants=syslog.service\nAfter=syslog.socket\n", []string{"syslog"}, "after: syslog.socket left out"},
		{"with a service of its name", "[Unit]\nWants=both.socket\nAfter=dev.socket\n", []string{"both", "dev"}, ""},
		{"not installed", "[Unit]\nAfter=elsewhere.socket\n", []string{"elsewhere"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, out := t.TempDir(), t.TempDir()
			for name, text := range map[string]string{
				"app.socket":        "[Socket]\nListenStream=/run/app.sock\n",
				"app-log.socket":    "[Socket]\nService=app.service\nListenStream=/run/app-log.sock\n",
				"app-audit.socket":  "[Socket]\nService=app.service\nListenNetlink=audit 1\n",
				"dev-kernel.socket": "[Socket]\nService=dev.service\nListenStream=/run/dev.sock\n",
				"syslog.socket":     "[Socket]\nListenStream=/run/syslog.sock\n",
				"gone.socket":       "[Socket]\nService=nowhere.service\nListenStream=/run/gone.sock\n",
				"both.socket":       "[Socket]\nService=dev.service\nListenStream=/run/both.sock\n",
				"acc.socket":        "[Socket]\nAccept=yes\nListenStream=/run/acc.sock\n",
				"acc@.service":      svc,
				"dev.service":       svc, "both.service": svc,
				"app.service": c.unit + "[Service]\nExecStart=/bin/true\n",
			} {
				writeUnit(t, dir, name, text)
			}
			if err := os.Symlink("/dev/null", filepath.Join(dir, "off.socket")); err != nil {
				t.Fatal(err)
			}
			cfg, warns, err := ConvertSystemdUnitIn(filepath.Join(dir, "app.service"), []string{dir})
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Concat(cfg.depends, cfg.waitsFor, cfg.wants, cfg.after, cfg.before); !slices.Equal(got, c.deps) {
				t.Errorf("dependencies %q, want %q", got, c.deps)
			}
			if noted := slices.ContainsFunc(warns, func(w SystemdWarning) bool {
				if strings.Contains(w.Msg, "left out") && (w.Level == "WARN") != strings.Contains(w.Msg, "if slinit has a service") {
					t.Errorf("level %s: %s", w.Level, w.Msg)
				}
				return (strings.Contains(w.Msg, "left out") || strings.Contains(w.Msg, "is read as a socket")) &&
					(c.note == "" || strings.Contains(w.Msg, c.note))
			}); noted != (c.note != "") {
				t.Errorf("want note %q: %v", c.note, warns)
			}
			if c.name == "not installed" {
				return // it is to exist where the file goes
			}
			var buf bytes.Buffer
			EmitSlinitFile(&buf, cfg)
			for name, text := range map[string]string{"app": buf.String(), "dev": "type = internal\n", "both": "type = internal\n",
				"acc": "type = internal\n", "syslog": "type = internal\n"} {
				if err := os.WriteFile(filepath.Join(out, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			ss := service.NewServiceSet(&testReloadLogger{})
			dl := NewDirLoader(ss, []string{out})
			ss.SetLoader(dl)
			if _, err := dl.LoadService("app"); err != nil {
				t.Errorf("the converted file does not load: %v\n%s", err, buf.String())
			}
		})
	}
}

// The loader may have a slinit service x beside an x.socket that belongs to
// another service. A line on x.socket beside Sockets=x.socket is an edge on
// that service, as it was; without Sockets= the line only names the socket.
func TestSocketRefOnNativeServiceIsKept(t *testing.T) {
	for _, c := range []struct {
		unit, sockets string
		want          []service.DependencyType
		onX           bool // the edge is x's, on b
	}{
		{"After=x.socket\n", "Sockets=x.socket\n", []service.DependencyType{service.DepAfter}, false},
		{"Wants=x.socket\n", "Sockets=x.socket\n", []service.DependencyType{service.DepWaitsFor}, false},
		{"Before=x.socket\n", "Sockets=x.socket\n", []service.DependencyType{service.DepBefore}, true},
		{"Wants=x.socket\n", "", nil, false},
	} {
		t.Run(c.unit+c.sockets, func(t *testing.T) {
			root := t.TempDir()
			units := filepath.Join(root, "units")
			if err := os.Mkdir(filepath.Join(root, "slinit.d"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeServiceFile(t, filepath.Join(root, "slinit.d"), "x", "type = internal\n")
			writeUnit(t, units, "x.socket", "[Socket]\nListenStream="+root+"/x.sock\nService=b.service\n")
			writeUnit(t, units, "b.service", "[Unit]\n"+c.unit+"[Service]\n"+c.sockets+"ExecStart=/bin/true\n")
			ss, dl, _ := cycleLoader(t, root)
			from, err := dl.LoadService("b")
			if err != nil {
				t.Fatal(err)
			}
			to := "x"
			if c.onX {
				to = "b"
				if from = ss.FindService("x", false); from == nil {
					t.Fatal("x is not loaded")
				}
			}
			var got []service.DependencyType
			for _, d := range from.Record().Dependencies() {
				if d.To.Name() == to {
					got = append(got, d.DepType)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("edges %v, want %v", got, c.want)
			}
		})
	}
}
