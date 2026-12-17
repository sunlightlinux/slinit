package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// failDropinDir makes listing, and with stat also a stat of, the directory
// dir fail with err.
func failDropinDir(t *testing.T, dir string, err error, stat bool) {
	t.Helper()
	t.Cleanup(func() { readDropinDir, statDropinDir = os.ReadDir, os.Stat })
	readDropinDir = func(d string) ([]os.DirEntry, error) {
		if d == dir {
			return nil, &os.PathError{Op: "open", Path: d, Err: err}
		}
		return os.ReadDir(d)
	}
	statDropinDir = func(d string) (os.FileInfo, error) {
		if d == dir && stat {
			return nil, &os.PathError{Op: "stat", Path: d, Err: err}
		}
		return os.Stat(d)
	}
}

// Which drop-in directories that cannot be listed fail a load. The others
// must not take every unit of the instance with them.
func TestDropinDirectoryErrors(t *testing.T) {
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	writeTree(t, filepath.Join(lib, "web.service.d", "10-a.conf"), "[Service]\n")
	d := filepath.Join(etc, "web.service.d")
	const fails, warns, nothing = "fails", "warns", "nothing"
	for _, tc := range []struct {
		name   string
		err    error
		stat   bool
		user   bool
		want   string
		naming string
	}{
		{"no descriptor", syscall.EMFILE, false, true, fails, d},
		{"no memory", syscall.ENOMEM, false, true, fails, d},
		{"input/output error", syscall.EIO, false, true, fails, d},
		{"name too long", syscall.ENAMETOOLONG, false, false, nothing, ""},
		{"symlink loop", syscall.ELOOP, false, false, nothing, ""},
		{"unlistable, user", syscall.EACCES, false, true, warns, d},
		{"unlistable, system", syscall.EACCES, false, false, map[bool]string{true: fails, false: warns}[os.Geteuid() == 0], d},
		{"unsearchable, user", syscall.EACCES, true, true, warns, etc + ":"},
		{"unsearchable, system", syscall.EACCES, true, false, warns, etc + ":"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failDropinDir(t, d, tc.err, tc.stat)
			files, ws, err := systemdDropins(&ManagerScope{User: tc.user}, []string{etc, lib}, "web.service")
			got, text := nothing, ""
			if err != nil {
				got, text = fails, err.Error()
			} else if len(ws) == 1 {
				got, text = warns, ws[0].Msg
			} else if len(ws) > 1 {
				t.Errorf("warned more than once: %v", ws)
			}
			if got != tc.want || !strings.Contains(text, tc.naming) {
				t.Errorf("%s (%s), want %s naming %s", got, text, tc.want, tc.naming)
			}
			if want := []string{filepath.Join(lib, "web.service.d", "10-a.conf")}; err == nil && !slices.Equal(files, want) {
				t.Errorf("drop-ins %q, want %q", files, want)
			}
		})
	}
}

// The real errors: a user instance whose /etc unit directory is not for it,
// and a unit whose NAME.d is longer than a file name may be.
func TestUnitLoadsBesideAnUnusableDropinDirectory(t *testing.T) {
	root := t.TempDir()
	long := strings.Repeat("a", 255-len(".service"))
	closed := filepath.Join(root, "closed")
	if err := os.Mkdir(closed, 0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", long} {
		writeTree(t, filepath.Join(root, "home", name+".service"), "[Service]\nExecStart=/usr/bin/web\n")
		ss := service.NewServiceSet(&testConsumerLogger{})
		dl := NewDirLoader(ss, []string{filepath.Join(root, "slinit.d")})
		dl.SetSystemdDirs([]string{closed, filepath.Join(root, "home")})
		dl.SetScope(&ManagerScope{User: true})
		ss.SetLoader(dl)
		if _, err := dl.LoadService(name); err != nil {
			t.Errorf("%.20s: %v", name, err)
		}
	}
}

// The socket, timer and path units of a service fail its load by the same
// rule: a reload that could not read one took it away from the service.
func TestUnreadableTriggerDropinsFailTheLoad(t *testing.T) {
	root := t.TempDir()
	writeTree(t, filepath.Join(root, "web.service"), "[Service]\nExecStart=/usr/bin/web\n")
	writeTree(t, filepath.Join(root, "web.socket"), "[Socket]\nListenStream=/run/web.sock\n")
	writeTree(t, filepath.Join(root, "web.timer"), "[Timer]\nOnCalendar=daily\n")
	writeTree(t, filepath.Join(root, "web.path"), "[Path]\nPathExists=/run/web\n")
	writeTree(t, filepath.Join(root, "conn@.service"), "[Service]\nExecStart=/usr/bin/conn\n")
	writeTree(t, filepath.Join(root, "conn.socket"), "[Socket]\nListenStream=/run/conn.sock\nAccept=yes\n")
	ss := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(ss, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{root})
	ss.SetLoader(dl)
	for name, units := range map[string][]string{"web": {"web.socket", "web.timer", "web.path"}, "conn": {"conn.socket"}} {
		svc, err := dl.LoadService(name)
		if err != nil {
			t.Fatal(err)
		}
		before := service.RenderShow(svc)
		for _, unit := range units {
			d := filepath.Join(root, unit+".d")
			failDropinDir(t, d, syscall.EMFILE, false)
			if _, err := dl.ReloadService(svc); err == nil || !strings.Contains(err.Error(), d) {
				t.Errorf("%s: reload: error %v, want one naming %s", unit, err, d)
			}
			svc = ss.FindService(name, false)
			if after := service.RenderShow(svc); after != before {
				t.Errorf("%s: the failed reload changed the service:\n%s\nwas\n%s", unit, after, before)
			}
		}
		readDropinDir = os.ReadDir
		if _, err := dl.ReloadService(svc); err != nil {
			t.Errorf("%s: once it can be read: %v", name, err)
		}
	}
}
