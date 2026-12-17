package config

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestParsePrivateUsers(t *testing.T) {
	for in, want := range map[string]string{
		"yes": "self", "true": "self", "self": "self", "Identity": "identity", "no": "",
	} {
		d, err := parseServiceContent("type = process\ncommand = /bin/true\nprivate-users = "+in+"\n", "p")
		if err != nil || d.PrivateUsers != want || d.NamespaceUser {
			t.Errorf("private-users = %s: %q namespace-user=%v, %v; want %q", in, d.PrivateUsers, d.NamespaceUser, err, want)
		}
	}
	for _, in := range []string{"full", "managed", "maybe", ""} {
		if _, err := parseServiceContent("type = process\ncommand = /bin/true\nprivate-users = "+in+"\n", "p"); err == nil ||
			!strings.Contains(err.Error(), "private-users") {
			t.Errorf("private-users = %q: err = %v, want it refused by name", in, err)
		}
	}
}

// What slinit-runner cannot set up inside the user namespace is refused
// when the service loads, with the reason, not at its start; each of
// them loads without private-users, and private-users with the rest of
// the sandbox.
func TestLoadPrivateUsersConflicts(t *testing.T) {
	dir := t.TempDir()
	loader := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), []string{dir})
	for i, c := range []struct{ lines, want string }{
		{"namespace-user = yes\n", "namespace-user"},
		{"namespace-user = yes\nnamespace-uid-map = 0:0:1\n", "namespace-user"},
		{"protect-proc = invisible\n", "protect-proc"},
		{"proc-subset = pid\n", "proc-subset"},
		{"network-namespace-path = /run/netns/x\n", "network-namespace-path"},
		{"ipc-namespace-path = /run/ipcns/x\n", "ipc-namespace-path"},
		{"mlockall = current\n", "mlockall"},
		{"smack-process-label = x\n", "smack-process-label"},
		{"chroot = /srv/jail\nmount-api-vfs = yes\n", "mount-api-vfs"},
		{"protect-proc = default\nproc-subset = all\n", ""},
		{"protect-system = strict\nprivate-devices = yes\nprotect-home = yes\nnamespace-net = yes\nprivate-pids = yes\n" +
			"run-as = root\nsystem-call-filter = @system-service\nrestrict-namespaces = yes\n", ""},
	} {
		name := string(rune('a' + i))
		base := "type = process\ncommand = /bin/true\n" + c.lines
		writeServiceFile(t, dir, name, base+"private-users = yes\n")
		svc, err := loader.LoadService(name)
		if c.want == "" {
			if err != nil {
				t.Errorf("%q with private-users: %v", c.lines, err)
			}
			_ = svc
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "private-users cannot be used with "+c.want) {
			t.Errorf("%q with private-users: err = %v, want %s refused", c.lines, err, c.want)
		}
		writeServiceFile(t, dir, name+"2", base)
		if _, err := loader.LoadService(name + "2"); err != nil {
			t.Errorf("%q without private-users: %v", c.lines, err)
		}
	}
}

// A tmpfs for an owner the namespace does not map cannot be mounted
// (EINVAL), so the service is refused when it loads, where its IDs are
// known by then. Without private-users any owner will do.
func TestLoadPrivateUsersTmpfsOwner(t *testing.T) {
	dir := t.TempDir()
	loader := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), []string{dir})
	for i, c := range []struct{ lines, want string }{
		{"private-users = yes\ntemporary-filesystem = /mnt:uid=81,mode=0700\n", "uid 81"},
		{"private-users = yes\ntemporary-filesystem = /mnt:mode=0700 /srv:gid=81\n", "gid 81"},
		{"private-users = yes\ntemporary-filesystem = /mnt:uid=0,gid=0 /srv\n", ""},
		{"private-users = yes\nsupplementary-groups = 81\ntemporary-filesystem = /mnt:gid=81\n", ""},
		{"private-users = yes\nsupplementary-groups = 81\ntemporary-filesystem = /mnt:uid=81\n", "uid 81"},
		{"private-users = yes\nrun-as = no-such-user-yet\ntemporary-filesystem = /mnt:uid=81\n", ""},
		{"private-users = yes\ndynamic-user = yes\ntemporary-filesystem = /mnt:uid=81\n", ""},
		{"private-users = identity\ntemporary-filesystem = /mnt:uid=81\n", ""},
		{"private-users = identity\ntemporary-filesystem = /mnt:uid=65536\n", "uid 65536"},
		{"temporary-filesystem = /mnt:uid=81\n", ""},
		// The kernel reads 0121 as 81, and refuses each uid= it cannot map.
		{"private-users = yes\nsupplementary-groups = 81\ntemporary-filesystem = /mnt:gid=0121\n", ""},
		{"private-users = yes\nsupplementary-groups = 81\ntemporary-filesystem = /mnt:gid=0x51\n", ""},
		{"private-users = yes\nsupplementary-groups = 121\ntemporary-filesystem = /mnt:gid=0121\n", "gid 81"},
		{"private-users = yes\ntemporary-filesystem = /mnt:uid=81,uid=0\n", "uid 81"},
	} {
		name := "t" + string(rune('a'+i))
		writeServiceFile(t, dir, name, "type = process\ncommand = /bin/true\n"+c.lines)
		_, err := loader.LoadService(name)
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want+" is not one that private-users")) {
			t.Errorf("%q: err = %v, want %q", c.lines, err, c.want)
		}
	}
	// A user's own instance maps its own user only, root not even.
	d := &ServiceDescription{PrivateUsers: process.PrivateUsersSelf, TemporaryFileSystem: []string{"/mnt:uid=4000000000"}}
	if privateUsersTmpfs(d, true) == "" {
		t.Error("a user instance: uid 4000000000 passed")
	}
}

// The setting reaches the process that is started: accepted and then
// dropped on the way, the service would run without its namespace and
// nothing would say so. A reload that takes the setting out undoes it.
func TestPrivateUsersReachesTheProcess(t *testing.T) {
	dir := t.TempDir()
	loader := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), []string{dir})
	for _, c := range []struct{ typ, value, want string }{
		{"process", "yes", "self"}, {"scripted", "self", "self"}, {"bgprocess", "identity", "identity"}, {"process", "no", ""},
	} {
		name := c.typ + "-" + c.value
		lines := "type = " + c.typ + "\ncommand = /bin/true\nprivate-users = " + c.value + "\n"
		if c.typ == "bgprocess" {
			lines += "pid-file = /run/x.pid\n"
		}
		writeServiceFile(t, dir, name, lines)
		svc, err := loader.LoadService(name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var p process.ExecParams
		svc.Record().ApplyProcessAttrs(&p)
		if p.PrivateUsers != c.want {
			t.Errorf("%s: PrivateUsers = %q in the parameters of the start; want %q", name, p.PrivateUsers, c.want)
		}
	}
}

// PrivateUsers= becomes private-users, the last valid line winning, and
// is left out with a warning, as it always was, where slinit cannot do
// both: the unit must go on loading.
func TestSystemdPrivateUsers(t *testing.T) {
	for _, c := range []struct {
		name, lines, want, warn string
	}{
		{"yes", "PrivateUsers=yes\n", "self", ""},
		{"self", "PrivateUsers=self\n", "self", ""},
		{"identity", "PrivateUsers=identity\n", "identity", ""},
		{"no", "PrivateUsers=no\n", "", ""},
		{"undone", "PrivateUsers=yes\nPrivateUsers=no\n", "", ""},
		{"empty", "PrivateUsers=yes\nPrivateUsers=\n", "self", "PrivateUsers"},
		{"full", "PrivateUsers=yes\nPrivateUsers=full\n", "", "PrivateUsers=full is not carried"},
		{"upower", "ProtectSystem=strict\nProtectHome=yes\nPrivateUsers=yes\nCapabilityBoundingSet=\n", "self", ""},
		{"protect-proc", "PrivateUsers=yes\nProtectProc=invisible\n", "", "not carried beside ProtectProc=invisible"},
		{"protect-proc undone", "ProtectProc=invisible\nPrivateUsers=yes\nProtectProc=default\n", "self", ""},
		{"proc-subset", "ProcSubset=pid\nPrivateUsers=identity\n", "", "not carried beside ProcSubset=pid"},
		{"netns", "PrivateUsers=yes\nNetworkNamespacePath=/run/netns/x\n", "", "not carried beside NetworkNamespacePath="},
		{"root directory", "PrivateUsers=yes\nRootDirectory=/srv/jail\n", "", "not carried beside RootDirectory="},
		{"tmpfs owner", "PrivateUsers=yes\nTemporaryFileSystem=/a:mode=0700 /b:mode=0700,uid=81\n", "", "not carried beside TemporaryFileSystem="},
		{"tmpfs of root", "PrivateUsers=yes\nTemporaryFileSystem=/a:uid=0,gid=0\n", "self", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+c.lines)
			if d.PrivateUsers != c.want {
				t.Errorf("private-users = %q; want %q", d.PrivateUsers, c.want)
			}
			if why := privateUsersConflict(d); why != "" {
				t.Errorf("the loader would refuse it: %s", why)
			}
			var got []string
			for _, w := range warns {
				if w.Level == "WARN" && strings.Contains(w.Msg, "PrivateUsers") {
					got = append(got, w.Msg)
				}
			}
			if joined := strings.Join(got, "\n"); (c.warn == "") != (joined == "") || !strings.Contains(joined, c.warn) {
				t.Errorf("warnings %q; want %q", joined, c.warn)
			}
		})
	}
}
