package main

import "testing"

func TestIDsOutOfRangeAreRefused(t *testing.T) {
	for _, s := range []string{"4294967296", "4294967295", "-1"} {
		if id, err := lookupUID(s); err == nil {
			t.Errorf("uid %s accepted as %d", s, id)
		}
		if id, err := lookupGID(s); err == nil {
			t.Errorf("gid %s accepted as %d", s, id)
		}
	}
}

// --user "$USER_OF_SERVICE" with the variable unset started the daemon
// as root.
func TestAnEmptyUserIsRefused(t *testing.T) {
	for _, args := range [][]string{{"--user", ""}, {"--user="}, {"--user", ":daemon"}, {"--group", ""}} {
		if opts, err := parseArgs(append([]string{"svc", "--start"}, args...)); err == nil {
			t.Errorf("%q accepted: user %q group %q", args, opts.User, opts.Group)
		}
	}
}

func TestAnEmptyAttachedValueDoesNotTakeTheNextArgument(t *testing.T) {
	opts, err := parseArgs([]string{"svc", "--chdir=", "--exec", "/x"})
	if err != nil || opts.ChDir != "" || opts.Exec != "/x" {
		t.Errorf("chdir %q exec %q, %v", opts.ChDir, opts.Exec, err)
	}
}
