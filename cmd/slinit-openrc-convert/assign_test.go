package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// convertToDesc runs a script through the converter and the parser the
// loader uses, and returns what slinit would read.
func convertToDesc(t *testing.T, body string) (*config.ServiceDescription, string, []warning) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "svc")
	if err := os.WriteFile(path, []byte("#!/sbin/openrc-run\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, warns, err := convertScript(path, "/usr/sbin/openrc-run")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	emitSlinitFile(&buf, cfg)
	desc, err := config.Parse(bytes.NewReader(buf.Bytes()), "svc", "svc")
	if err != nil {
		t.Fatalf("output does not parse: %v\n%s", err, buf.String())
	}
	return desc, buf.String(), warns
}

// A value is what the shell makes of it: a trailing comment, a second
// assignment on the line and a backslash inside "..." are not part of
// it. Taken as written, the comment became arguments of the daemon and
// \" reached it as a quote character.
func TestAssignmentsAreReadAsShellWords(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		argv       []string
		runAs      string
	}{
		{"trailing comment", "command=/usr/bin/foo # the daemon\ncommand_args=\"-a -b\" # args\ncommand_background=yes\n",
			[]string{"/usr/bin/foo", "-a", "-b"}, ""},
		{"semicolon", "command=/usr/bin/foo;\ncommand_background=yes\n",
			[]string{"/usr/bin/foo"}, ""},
		{"two assignments", "command=\"/usr/bin/foo\" command_user=\"nobody\"\ncommand_args=-a\ncommand_background=yes\n",
			[]string{"/usr/bin/foo", "-a"}, "nobody"},
		{"escaped quotes group a word", "command=/usr/bin/foo\ncommand_args=\"--name \\\"a b\\\" --p 'x y'\"\ncommand_background=yes\n",
			[]string{"/usr/bin/foo", "--name", "a b", "--p", "x y"}, ""},
		{"escaped backslash", "command=/usr/bin/foo\ncommand_args=\"-a \\\"x\\\\\\\\y\\\"\"\ncommand_background=yes\n",
			[]string{"/usr/bin/foo", "-a", `x\y`}, ""},
		{"no-break space", "command=/usr/bin/foo\ncommand_args=\"--name a\u00a0b\"\ncommand_background=yes\n",
			[]string{"/usr/bin/foo", "--name", "a\u00a0b"}, ""},
		{"empty argument", "command=/usr/bin/foo\ncommand_args='-a \"\" -b'\ncommand_background=yes\n",
			[]string{"/usr/bin/foo", "-a", "", "-b"}, ""},
	} {
		desc, out, _ := convertToDesc(t, tc.body)
		if !reflect.DeepEqual(desc.Command, tc.argv) {
			t.Errorf("%s: argv = %q, want %q\n%s", tc.name, desc.Command, tc.argv, out)
		}
		if desc.RunAs != tc.runAs {
			t.Errorf("%s: run-as = %q, want %q\n%s", tc.name, desc.RunAs, tc.runAs, out)
		}
	}
}

// command_args goes through eval in OpenRC, so a redirect, a pipe or a
// glob in it is acted on by the shell: the script is wrapped, as for
// any value the shell has to compute.
func TestCommandArgsWithShellSyntaxIsWrapped(t *testing.T) {
	for _, args := range []string{"-a > /tmp/x", "-a | cat", "-a *.conf", "-a; id", "'unterminated"} {
		_, out, warns := convertToDesc(t, "command=/usr/bin/foo\ncommand_args=\""+args+"\"\ncommand_background=yes\n")
		if !bytes.Contains([]byte(out), []byte("type = scripted")) {
			t.Errorf("command_args=%q was not wrapped:\n%s", args, out)
		}
		found := false
		for _, w := range warns {
			found = found || w.level == "WARN"
		}
		if !found {
			t.Errorf("command_args=%q: no WARN", args)
		}
	}
}

// Variables OpenRC acts on without a directive here are reported: a
// daemon with notify="fd:3" or a retry schedule converted in silence
// lost its readiness signal and its stop sequence.
func TestUnmappedOpenrcVariablesWarn(t *testing.T) {
	for _, v := range []string{"notify", "retry", "stopgroup", "procname", "start_inactive"} {
		_, _, warns := convertToDesc(t, "command=/usr/bin/foo\ncommand_background=yes\n"+v+"=\"x\"\n")
		found := false
		for _, w := range warns {
			found = found || w.level == "WARN" && bytes.Contains([]byte(w.msg), []byte(v))
		}
		if !found {
			t.Errorf("%s: no WARN naming it: %v", v, warns)
		}
	}
}

// A converted supervise-daemon service is limited as supervise-daemon
// limits it: it got slinit's own 3 restarts in 10 seconds for what the
// script leaves unset, a period with a unit made the file fail to load,
// and a period of 0, which OpenRC counts for good, lifted the limit.
func TestSuperviseRespawnLimit(t *testing.T) {
	const head = "supervisor=supervise-daemon\ncommand=/usr/sbin/d\n"
	for _, tc := range []struct {
		name, vars string
		count      int
		interval   time.Duration
		delay      time.Duration
	}{
		{"unset", "", 10, 120 * time.Second, 0},
		{"max only", "respawn_max=4\n", 4, 120 * time.Second, 0},
		{"period only", "respawn_period=60\n", 10, time.Minute, 0},
		{"units", "respawn_period=2min\nrespawn_delay=500ms\n", 10, 2 * time.Minute, 500 * time.Millisecond},
		{"period 0", "respawn_period=0\n", 10, 100 * 365 * 24 * time.Hour, 0},
		{"unlimited", "respawn_max=0\n", 0, 120 * time.Second, 0},
		{"not a value", "respawn_period=soon\nrespawn_max=lots\n", 10, 120 * time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			desc, out, _ := convertToDesc(t, head+tc.vars)
			if desc.RestartLimitCount != tc.count {
				t.Errorf("restart-limit-count = %d, want %d\n%s", desc.RestartLimitCount, tc.count, out)
			}
			// "period 0" asks for "no shorter than", the others for equality.
			if got := desc.RestartInterval; got != tc.interval && (tc.name != "period 0" || got < tc.interval) {
				t.Errorf("restart-limit-interval = %v, want %v\n%s", got, tc.interval, out)
			}
			if tc.delay != 0 && desc.RestartDelay != tc.delay {
				t.Errorf("restart-delay = %v, want %v\n%s", desc.RestartDelay, tc.delay, out)
			}
		})
	}
}
