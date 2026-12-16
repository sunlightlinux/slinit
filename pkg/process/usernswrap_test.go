package process

import (
	"slices"
	"syscall"
	"testing"
)

// The runner trusts an owner the user namespace does not map, as the
// host's root in a container, unless slinit says that it made that
// namespace itself.
func TestWrapWithRunnerSaysUserNamespace(t *testing.T) {
	for _, c := range []struct {
		name string
		p    ExecParams
		want bool
	}{
		{"mount namespace only", ExecParams{Cloneflags: syscall.CLONE_NEWNS}, false},
		{"namespace-user", ExecParams{Cloneflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWUSER}, true},
		{"private-users", ExecParams{Cloneflags: syscall.CLONE_NEWNS, PrivateUsers: PrivateUsersSelf}, true},
	} {
		c.p.RunnerPath, c.p.Command = "/r", []string{"/bin/true"}
		argv := wrapWithRunner(c.p)
		flags := argv[:slices.Index(argv, "--")]
		if slices.Contains(flags, "--user-namespace") != c.want {
			t.Errorf("%s: %v; --user-namespace expected: %v", c.name, argv, c.want)
		}
	}
}
