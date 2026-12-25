package util

import (
	"os/user"
	"slices"
	"testing"
)

func TestDaemonEnv(t *testing.T) {
	root, err := user.LookupId("0")
	if err != nil {
		t.Skip(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	caller := []string{"HOME=/home/admin", "USER=admin", "LANG=C", "SVCNAME=web", "RC_SVCNAME=web",
		"SSD_NICELEVEL=1", "EINFO_QUIET=yes", "PATH=/usr/libexec/rc/bin:/usr/sbin:/lib/rc/sbin:/bin", "RCX=1"}
	for _, tc := range []struct {
		what, user string
		env, want  []string
	}{
		{"no user", "", caller,
			[]string{"HOME=/home/admin", "USER=admin", "LANG=C", "PATH=/usr/sbin:/bin", "RCX=1"}},
		{"by name", root.Username, caller,
			[]string{"LANG=C", "PATH=/usr/sbin:/bin", "RCX=1", "HOME=" + root.HomeDir, "USER=" + root.Username}},
		{"by uid", "0", caller,
			[]string{"LANG=C", "PATH=/usr/sbin:/bin", "RCX=1", "HOME=" + root.HomeDir, "USER=" + root.Username}},
		{"no passwd entry", "3999999999", []string{"HOME=/h", "USER=u"}, []string{"HOME=/h", "USER=u"}},
		{"none at boot", "", []string{"USER=u"}, []string{"USER=u", "HOME=" + me.HomeDir}},
	} {
		if got := DaemonEnv(slices.Clone(tc.env), tc.user); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.what, got, tc.want)
		}
	}
}
