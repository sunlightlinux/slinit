package config

import (
	"fmt"
	"strings"
	"testing"
)

func sockAttrs(d *ServiceDescription) string {
	o := &d.SocketOpts
	return fmt.Sprintf("%o %v %v %o", o.Modes, o.UIDs, o.GIDs, o.DirectoryModes)
}

// The mode, owner and directory mode are given once for every listener or,
// with +=, once per socket-listen, as socket-fdname is.
func TestSocketModePerListenerSetting(t *testing.T) {
	const two = "socket-listen = /run/a\nsocket-listen += /run/b\n"
	for _, c := range []struct{ body, want, err string }{
		{two, "[] [] [] []", ""},
		{two + "socket-permissions = 660\nsocket-uid = 5\nsocket-gid = 6\nsocket-directory-mode = 711\n", "[660] [5] [6] [711]", ""},
		{two + "socket-permissions = 660\nsocket-permissions += 0600\nsocket-uid = -1\nsocket-uid += 5\n" +
			"socket-gid += 6\nsocket-gid += -1\nsocket-directory-mode = 0755\nsocket-directory-mode += 0700\n",
			"[660 600] [-1 5] [6 -1] [755 700]", ""},
		{two + "socket-permissions = 660\nsocket-permissions += 0600\nsocket-permissions = 640\n", "[640] [] [] []", ""},
		{"socket-permissions = 660\n", "[660] [] [] []", ""}, // of no use, as before
		{two + "socket-permissions = 1\nsocket-permissions += 2\nsocket-permissions += 3\n", "", "socket-permissions gives 3 values for 2 socket-listen"},
		{"socket-listen = /run/a\nsocket-uid = 1\nsocket-uid += 2\n", "", "socket-uid gives 2 values for 1 socket-listen"},
		{"socket-listen = /run/a\nsocket-gid = 1\nsocket-gid += 2\n", "", "socket-gid gives 2 values for 1 socket-listen"},
		{"socket-listen = /run/a\nsocket-directory-mode = 711\nsocket-directory-mode += 700\n", "", "socket-directory-mode gives 2 values for 1 socket-listen"},
		{two + "socket-permissions = 660\nsocket-permissions += -1\n", "", "invalid socket permissions"},
		{two + "socket-permissions = 660\nsocket-permissions += 10000\n", "", "invalid socket permissions"},
	} {
		d, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+c.body), "x", "x")
		if err == nil {
			err = validateSocketOptions(d)
		}
		switch {
		case c.err != "":
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: error %v, want %q", c.body, err, c.err)
			}
		case err != nil:
			t.Errorf("%q: %v", c.body, err)
		case sockAttrs(d) != c.want:
			t.Errorf("%q: %s, want %s", c.body, sockAttrs(d), c.want)
		}
	}
}
