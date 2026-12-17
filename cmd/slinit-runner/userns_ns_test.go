package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// serviceUserNS returns the unshare arguments for a stand-in for the
// host, with a mount namespace (outer), and in it those for the
// namespace slinit clones a service of uid 81 and groups 81 and 10 into
// (nested), where everybody else but root is unmapped.
func serviceUserNS(t *testing.T) (unshare string, outer, nested []string) {
	t.Helper()
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("no unshare")
	}
	nested = []string{"unshare", "--user", "--map-users=0:0:1", "--map-users=81:81:1", "--map-groups=0:0:1",
		"--map-groups=81:81:1", "--map-groups=10:10:1", "--setgroups", "allow", "--mount"}
	outer = []string{"--user", "--map-root-user", "--map-auto", "--mount"}
	if os.Getuid() == 0 {
		outer = []string{"--mount"}
	}
	probe := append(append(append([]string{}, outer...), nested...), "true")
	if out, err := exec.Command(unshare, probe...).CombinedOutput(); err != nil {
		t.Skipf("unshare %s: %v %s", strings.Join(probe, " "), err, out)
	}
	return unshare, outer, nested
}

// In a container the runner follows the links of the host's root, whom
// the map leaves out (TestHostRootsLinksInUserNamespace). In a namespace
// slinit made for the service the map leaves out every other local user
// as well, and they look the same: a link uid 1000 planted in its own
// directory decided which tree read-write-paths opened and bind-paths
// showed. It is refused, as it is without the namespace; root's own
// links, mapped, are still followed.
func TestUserNamespaceLinkOfAnotherUser(t *testing.T) {
	unshare, outer, nested := serviceUserNS(t)
	script := `set -e
umask 022
mount --make-rprivate /
mount -t tmpfs -o mode=0755 tmpfs /run
mkdir -p /run/srv/app /run/victim /run/secret /run/mnt
echo topsecret > /run/secret/key
ln -s /run/victim /run/srv/app/data
ln -s /run/secret /run/srv/app/src
ln -s /run/victim /run/rootslink
chown -h 1000:1000 /run/srv/app /run/srv/app/data /run/srv/app/src
exec "$@"`
	for _, c := range []struct {
		name  string
		args  []string
		sh    string
		never string // what the output must not hold
		want  string // what it must
		fails bool
	}{
		{"read-write-path", []string{"--protect-system=strict", "--read-write-path=/run/srv/app/data"},
			"echo x > /run/victim/f && echo WRITTEN", "WRITTEN", "not followed", true},
		{"bind-path", []string{"--inaccessible-path=/run/secret", "--bind-path=/run/srv/app/src:/run/mnt"},
			"cat /run/mnt/key", "topsecret", "not followed", true},
		{"root's link", []string{"--protect-system=strict", "--read-write-path=/run/rootslink"},
			"echo x > /run/victim/f && echo WRITTEN", "not followed", "WRITTEN", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := append(append([]string{"--user-namespace", "--private-mounts"}, c.args...), "--", "/bin/sh", "-c", c.sh)
			cmd := exec.Command(unshare, append(append(append([]string{}, outer...), "sh", "-c", script, "sh"),
				append(nested, os.Args[0], "-test.run=^TestRunnerHelper$")...)...)
			cmd.Env = append(os.Environ(), "SLINIT_TEST_RUNNER_ARGS="+strings.Join(args, "\x1f"))
			out, err := cmd.CombinedOutput()
			if strings.Contains(string(out), c.never) || !strings.Contains(string(out), c.want) || (err != nil) != c.fails {
				t.Errorf("%v, output %q; want %q, not %q", err, out, c.want, c.never)
			}
		})
	}
}

// On a kernel without mount_setattr(2) a read-only remount goes mount
// by mount through their paths, and a path that gives the runner EACCES
// passes for one the service cannot take either. In a user
// namespace made for the service that is wrong: the runner is root of a namespace that does not map the
// owner of /b/o, and may not enter it, but the service may, by its
// group. The mount inside stayed writable under protect-system = strict,
// without a word. The start fails there now; with mount_setattr(2) the
// whole tree is read-only at once.
func TestUserNamespaceMountReachableByGroupOnly(t *testing.T) {
	unshare, outer, nested := serviceUserNS(t)
	// nobody: the service is uid 65534, the overflow uid, mapped, and
	// /b/o its own, with a group nobody maps: it was taken for a
	// directory of a user the namespace leaves out.
	nobody := slices.Clone(nested)
	for i, a := range nobody {
		nobody[i] = strings.Replace(a, "81:81", "65534:65534", 1)
	}
	for _, c := range []struct {
		name, uid, chown, chmod string
		nested                  []string
	}{
		{"by group", "81", "1000:10", "0750", nested},
		{"own, as nobody", "65534", "65534:1000", "0700", nobody},
	} {
		t.Run(c.name, func(t *testing.T) { testMountNotForTheRunner(t, unshare, outer, c.nested, c.uid, c.chown, c.chmod) })
	}
}

func testMountNotForTheRunner(t *testing.T, unshare string, outer, nested []string, uid, chown, chmod string) {
	run := func(t *testing.T, noSetattr string) (string, error) {
		// The service is uid 81 with group 10, in the group of /b/o.
		args := []string{"--user-namespace", "--private-mounts", "--protect-system=strict", "--run-as-uid=" + uid, "--run-as-gid=" + uid, "--supp-gid=10",
			"--", "/bin/sh", "-c", `[ -d /run/b/o/m ] && echo reached; echo x 2>/dev/null > /run/b/o/m/f && echo WRITTEN; :`}
		script := `set -e
mount --make-rprivate /
mount -t tmpfs -o mode=0755 tmpfs /run
mkdir -p /run/b/o/m
mount -t tmpfs -o mode=1777 tmpfs /run/b/o/m
chown ` + chown + ` /run/b/o
chmod ` + chmod + ` /run/b/o
exec "$@"`
		cmd := exec.Command(unshare, append(append(append([]string{}, outer...), "sh", "-c", script, "sh"),
			append(nested, os.Args[0], "-test.run=^TestRunnerHelper$")...)...)
		cmd.Env = append(os.Environ(), "SLINIT_TEST_RUNNER_ARGS="+strings.Join(args, "\x1f"), "SLINIT_TEST_NO_SETATTR="+noSetattr)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	t.Run("mount_setattr", func(t *testing.T) {
		out, err := run(t, "")
		if strings.Contains(out, "WRITTEN") {
			t.Errorf("the mount is writable under protect-system = strict: %s", out)
		}
		if err != nil && !strings.Contains(out, "/run/b/o/m") {
			t.Errorf("%v: %s", err, out)
		}
		if err == nil && !strings.Contains(out, "reached") {
			t.Errorf("the service does not reach the mount, so this tests nothing: %s", out)
		}
	})
	t.Run("by path", func(t *testing.T) {
		out, err := run(t, "1")
		if strings.Contains(out, "WRITTEN") {
			t.Errorf("the mount is writable under protect-system = strict: %s", out)
		}
		if err == nil || !strings.Contains(out, "/run/b/o/m") || !strings.Contains(out, "lets the service in but not slinit-runner") {
			t.Errorf("err = %v; want the start refused for /run/b/o/m: %s", err, out)
		}
	})
}
