package process

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// A service with a mount namespace sees its own credentials and no other
// service's, as under systemd, whoever it runs as.
func TestPrivateCredentials(t *testing.T) {
	if !inUserNS(t) {
		return
	}
	if err := unix.Mount("tmpfs", "/run", "tmpfs", 0, ""); err != nil {
		t.Skipf("mount tmpfs on /run: %v", err)
	}
	runner := buildRunner(t)
	openDirs(t, runner)
	const own, other = "slinit-test/own", "slinit-test/other"
	start := func(p ExecParams) ExecParams {
		p.ServiceName, p.RunnerPath = own, runner
		return p
	}
	cred := []CredentialSource{{Name: "key", Value: "mine"}}
	alias := "/run/alias" // as /var/run is, which a machine may not have
	if err := os.Symlink("/run", alias); err != nil {
		t.Fatal(err)
	}
	script := `{ cat /run/credentials/` + own + `/key || echo no own; cat /run/credentials/` + other + `/key || echo no other; } > "$OUT" 2>/dev/null`

	// Before any service has had a credential: the directory is there for
	// one that gets them while this service runs.
	runPrivate(t, start(ExecParams{Cloneflags: syscall.CLONE_NEWNS}), "true")
	if _, err := os.Stat(credentialsRoot); err != nil {
		t.Errorf("no directory to cover for a service started first: %v", err)
	}

	if _, err := SetupCredentials(other, []CredentialSource{{Name: "key", Value: "theirs"}}, 81, 81); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = CleanupCredentials(other); _ = CleanupCredentials(own) })
	if out, err := exec.Command("/bin/sh", "-ec", `mount -t tmpfs tmpfs /mnt
for j in jail plain; do
	mkdir -p /mnt/$j
	for d in bin sbin lib lib64 usr etc tmp dev run; do
		[ -e /$d ] || continue
		[ $j.$d = plain.run ] && continue
		mkdir /mnt/$j/$d
		mount --rbind /$d /mnt/$j/$d
	done
done
mkdir -p /mnt/plain/run/credentials/`+own+` && echo jails > /mnt/plain/run/credentials/`+own+`/key`).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, c := range []struct {
		name string
		p    ExecParams
		want string
	}{
		{"no namespace", ExecParams{Credentials: cred}, "minetheirs"},
		{"namespace-mount", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred}, "mineno other"},
		{"same user, sandbox", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred, RunAsUID: 81, RunAsGID: 81,
			ProtectSystem: "full", PrivateDevices: true}, "mineno other"},
		{"none of its own", ExecParams{Cloneflags: syscall.CLONE_NEWNS, RunAsUID: 81, RunAsGID: 81}, "no own no other"},
		{"private-users", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred, PrivateUsers: "self", RunAsUID: 81, RunAsGID: 81},
			"mineno other"},
		{"private-pids", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred, PrivatePIDs: true,
			ReadOnlyPaths: []string{"/usr"}}, "mineno other"},
		// What the description says comes after, and wins.
		{"inaccessible", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred,
			InaccessiblePaths: []string{"/run/credentials"}}, "no own no other"},
		{"named", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred,
			BindReadOnlyPaths: []string{"/run/credentials/" + other + ":/mnt"}}, "minetheirs"},
		{"named through a link", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred,
			BindReadOnlyPaths: []string{alias + "/credentials/" + other + ":/mnt"}}, "minetheirs"},
		{"bind destination", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred,
			BindPaths: []string{"/etc:/run/credentials/x"}}, "minetheirs"},
		{"temporary-filesystem", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred,
			TemporaryFileSystem: []string{"/run/credentials/x/y:ro"}}, "minetheirs"},
		{"no-exec-paths", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred,
			NoExecPaths: []string{"/run/credentials/" + other}}, "minetheirs"},
		{"exec-paths", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred, NoExecPaths: []string{"/mnt"},
			ExecPaths: []string{"-/run/credentials/" + other}}, "minetheirs"},
		// The directory itself, one above it and the service's own name
		// no other service.
		{"the directory", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred,
			ReadOnlyPaths: []string{"/run/credentials", "/run"}}, "mineno other"},
		{"its own", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred,
			ReadOnlyPaths: []string{"/run/credentials/" + own}}, "mineno other"},
		// A jail that has the host's /run, and one with a directory of
		// its own there.
		{"chroot with the host's /run", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred, Chroot: "/mnt/jail"},
			"mineno other"},
		{"chroot, none of its own", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Chroot: "/mnt/jail"}, "no own no other"},
		{"chroot with its own", ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred, Chroot: "/mnt/plain"}, "jails no other"},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() { _ = CleanupCredentials(own) }()
			if got := runPrivate(t, start(c.p), script); got != c.want {
				t.Errorf("its own and the other's credential: %q; want %q", got, c.want)
			}
		})
	}

	// It can add nothing beside them.
	got := runPrivate(t, start(ExecParams{Cloneflags: syscall.CLONE_NEWNS, Credentials: cred}),
		`{ mkdir /run/credentials/x 2>/dev/null && echo made || echo read-only; } > "$OUT"`)
	_ = CleanupCredentials(own)
	if got != "read-only" {
		t.Errorf("mkdir beside its credentials: %q", got)
	}

	// Where the runner may not mount (a map with no ID 0), the service
	// starts as before.
	p := start(ExecParams{Cloneflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWUSER})
	p.UidMappings = []syscall.SysProcIDMap{{ContainerID: 81, HostID: 0, Size: 1}}
	p.GidMappings = p.UidMappings
	if got := runPrivate(t, p, `id -u > "$OUT"`); got != "81" {
		t.Errorf("without the right to mount: uid %q; want it started as 81", got)
	}
}

// The runner is told only where the process has a mount namespace.
func TestPrivateCredentialsWrap(t *testing.T) {
	has := func(p ExecParams) bool {
		p.RunnerPath, p.Command = "/sbin/slinit-runner", []string{"/bin/true"}
		return slices.ContainsFunc(wrapWithRunner(p), func(a string) bool { return strings.HasPrefix(a, "--private-credentials=") })
	}
	if has(ExecParams{}) {
		t.Error("without a mount namespace it would cover the host's directory")
	}
	if !has(ExecParams{Cloneflags: syscall.CLONE_NEWNS}) {
		t.Error("not passed with one")
	}
}
