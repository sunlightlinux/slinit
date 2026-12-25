package config

import (
	"slices"
	"strings"
	"testing"
)

// cockpit.socket and the sssd sockets have commands of their own.
// They used to be reported and left out: cockpit's sign-in address was never
// written to /run/cockpit/issue.
func TestSystemdSocketHooks(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=9090\nExecStartPre=-/bin/mkdir -p /run/%N\n"+
		"ExecStartPost=-/usr/share/cockpit/issue/update-issue '' localhost\n"+
		"ExecStartPost=-/bin/ln -snf active.issue /run/cockpit/issue\n"+
		"ExecStopPost=-/bin/ln -snf inactive.issue /run/cockpit/issue\n")
	desc, warns := sockConvert(t, dir, "[Service]\nExecStart=/usr/bin/foo\nUser=nobody\n")
	o := desc.SocketOpts
	if want := []string{"/bin/sh", "-c", `"$@" || :`, "sh", "/bin/mkdir", "-p", "/run/foo"}; !slices.Equal(o.PreStart, want) {
		t.Errorf("socket-pre-start-command %q, want %q", o.PreStart, want)
	}
	if len(o.PostStart) != 3 || !strings.Contains(o.PostStart[2], "update-issue' '' 'localhost' || :") ||
		!strings.Contains(o.PostStart[2], "active.issue") {
		t.Errorf("socket-post-start-command %q", o.PostStart)
	}
	if want := []string{"/bin/ln", "-snf", "inactive.issue", "/run/cockpit/issue"}; !slices.Equal(o.PostStop, want) {
		t.Errorf("socket-post-stop-command %q, want %q", o.PostStop, want)
	}
	if err := validateSocketOptions(desc); err != nil {
		t.Error(err)
	}
	if sockWarned(warns, "not run") || sockWarned(warns, "no slinit equivalent") {
		t.Errorf("warnings: %v", warns)
	}
}

// What is not taken over is said, and never refuses the unit.
func TestSystemdSocketHooksLeftOut(t *testing.T) {
	const listen = "[Socket]\nListenStream=/run/a\n"
	for name, tc := range map[string]struct{ svc, socket, warn string }{
		// It works today without the check, which may fail.
		"a pre command that can fail the socket": {sockSvc, listen + "ExecStartPre=/usr/libexec/sssd/check -r nss\n",
			"socket-pre-start-command = /usr/libexec/sssd/check -r nss"},
		"the socket unit's own user":   {sockSvc, listen + "User=nobody\nExecStartPost=/bin/x\n", "the unit sets User"},
		"its own sandbox":              {sockSvc, listen + "PrivateTmp=yes\nExecStopPost=/bin/x\n", "the unit sets PrivateTmp"},
		"its own address filter":       {sockSvc, listen + "IPAddressDeny=any\nExecStartPost=/bin/x\n", "the unit sets IPAddressDeny"},
		"its own ingress filter":       {sockSvc, listen + "IPIngressFilterPath=/sys/fs/bpf/x\nExecStopPost=/bin/x\n", "the unit sets IPIngressFilterPath"},
		"its own egress filter":        {sockSvc, listen + "IPEgressFilterPath=/sys/fs/bpf/x\nExecStopPost=/bin/x\n", "the unit sets IPEgressFilterPath"},
		"another systemctl command":    {sockSvc, listen + "ExecStartPost=/usr/bin/systemctl start x\n", "no slinit equivalent"},
		"a line systemd refuses":       {sockSvc, listen + "ExecStartPost=\"\" x\n", "not run"},
		"ExecStopPre=":                 {sockSvc, listen + "ExecStopPre=/bin/x\n", "ExecStopPre=/bin/x has no slinit equivalent"},
		"a reset":                      {sockSvc, listen + "ExecStartPost=/bin/x\nExecStartPost=\n", ""},
		"a service without its socket": {"[Service]\nType=oneshot\nExecStart=/bin/foo\n", listen + "ExecStartPost=/bin/x\n", "are not opened"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeUnit(t, dir, "foo.socket", tc.socket)
			desc, warns := sockConvert(t, dir, tc.svc)
			o := desc.SocketOpts
			if len(o.PreStart)+len(o.PostStart)+len(o.PostStop) != 0 {
				t.Errorf("commands %q %q %q", o.PreStart, o.PostStart, o.PostStop)
			}
			if tc.warn != "" && !sockWarned(warns, tc.warn) {
				t.Errorf("no %q in %v", tc.warn, warns)
			}
			if len(desc.SocketPaths) != 1 {
				t.Errorf("socket-listen %q", desc.SocketPaths)
			}
		})
	}
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", listen+"ExecStartPost=/bin/x\nTimeoutSec=5\n")
	if _, warns := sockConvert(t, dir, sockSvc); !sockWarned(warns, "TimeoutSec=5 not carried") {
		t.Errorf("TimeoutSec=: %v", warns)
	}
}

// What is said of the commands names the socket unit, as the service has
// settings of the same names, and says where their variables come from.
func TestSystemdSocketHookWarningsNameTheUnit(t *testing.T) {
	dir := t.TempDir()
	writeUnit(t, dir, "foo.socket", "[Socket]\nListenStream=/run/a\nExecStartPre=-/bin/a $HOME\n"+
		"ExecStartPost=-+/bin/b\nExecStartPost=/bin/c $MAINPID\nExecStopPost=|/bin/d\n")
	_, warns := sockConvert(t, dir, sockSvc)
	n := 0
	for _, w := range warns {
		if !strings.Contains(w.Msg, "Exec") {
			continue
		}
		n++
		if !strings.HasPrefix(w.Msg, "foo.socket: ") || strings.Contains(w.Msg, "foo.socket: foo.socket") {
			t.Errorf("%q does not begin with the socket unit's name", w.Msg)
		}
	}
	if n < 4 || !sockWarned(warns, "ExecStartPre= uses $HOME — expanded when the command runs, from slinit's own environment") ||
		sockWarned(warns, "from the service's environment (") {
		t.Errorf("%d warnings: %v", n, warns)
	}
}

func TestParseSocketHooks(t *testing.T) {
	d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nsocket-listen = /run/a.sock\n"+
		"socket-pre-start-command = +/bin/a 'b c'\nsocket-post-start-command = /bin/d\nsocket-post-start-command += e\n"+
		"socket-post-stop-command = /bin/f\n"), "s", "/x")
	if err != nil {
		t.Fatal(err)
	}
	o := d.SocketOpts
	if !slices.Equal(o.PreStart, []string{"/bin/a", "b c"}) || !slices.Equal(o.PostStart, []string{"/bin/d", "e"}) ||
		!slices.Equal(o.PostStop, []string{"/bin/f"}) {
		t.Errorf("got %q %q %q", o.PreStart, o.PostStart, o.PostStop)
	}
	for _, bad := range []string{"", "socket-listen = /run/a.sock\nsocket-accept = yes\n"} {
		d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+bad+"socket-post-stop-command = /bin/f\n"), "s", "/x")
		if err == nil {
			err = validateSocketOptions(d)
		}
		if err == nil {
			t.Errorf("accepted with %q", bad)
		}
	}
}
