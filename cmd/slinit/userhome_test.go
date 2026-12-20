package main

import (
	"errors"
	"os"
	"os/user"
	"slices"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nss"
	"github.com/sunlightlinux/slinit/pkg/logging"
)

// A user instance started without HOME, or with one that is no absolute
// path, takes it from the user database, and so finds its services.
func TestUserInstanceWithoutHome(t *testing.T) {
	old := nss.LookupUserID
	t.Cleanup(func() { nss.LookupUserID = old })
	t.Setenv("XDG_CONFIG_HOME", "")
	logger := logging.New(logging.LevelError)
	for _, tc := range []struct{ home, passwd, want string }{
		{"", "/home/u", "/home/u"},
		{"rel", "/home/u", "/home/u"},
		{"/srv/own", "/home/u", "/srv/own"},
		{"", "", ""}, // unknown
	} {
		nss.LookupUserID = func(string) (*user.User, error) {
			if tc.passwd == "" {
				return nil, errors.New("unknown")
			}
			return &user.User{HomeDir: tc.passwd}, nil
		}
		t.Setenv("HOME", tc.home)
		setUserHome(logger)
		if got := os.Getenv("HOME"); got != tc.want {
			t.Errorf("HOME=%q, home directory %q: HOME is %q then, want %q", tc.home, tc.passwd, got, tc.want)
		}
		if tc.want == "" {
			continue
		}
		dirs := resolveServiceDirs("", false)
		for _, d := range []string{tc.want + "/.config/slinit.d", "/usr/lib/slinit.d/user"} {
			if !slices.Contains(dirs, d) {
				t.Errorf("HOME=%q: %s is not searched: %v", tc.home, d, dirs)
			}
		}
	}
}
