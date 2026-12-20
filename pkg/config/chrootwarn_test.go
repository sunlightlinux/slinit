package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// chroot confines the main command only; the commands beside it that get
// the rest of the confinement are named at load.
func TestChrootNamesCommandsOutside(t *testing.T) {
	old := OnServiceWarning
	t.Cleanup(func() { OnServiceWarning = old })
	for _, c := range []struct{ name, text, want string }{
		{"all", "chroot = /jail\nstop-command = /bin/a\nreload-command = /bin/b\nreload-post-command = /bin/c\n",
			"outside the jail run stop-command, reload-command, reload-post-command"},
		{"one", "chroot = /jail\nstop-command = +/bin/a\nreload-command = /bin/b\n", "outside the jail run reload-command"},
		{"asked for", "chroot = /jail\nstop-command = +/bin/a\n", ""},
		{"no other command", "chroot = /jail\n", ""},
		{"no chroot", "stop-command = /bin/a\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			OnServiceWarning = func(svc, msg string) { got = append(got, svc+": "+msg) }
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "svc"), []byte("type = process\ncommand = /bin/true\n"+c.text), 0o644); err != nil {
				t.Fatal(err)
			}
			set := service.NewServiceSet(&testReloadLogger{})
			if _, err := NewDirLoader(set, []string{dir}).LoadService("svc"); err != nil {
				t.Fatal(err)
			}
			all := strings.Join(got, "\n")
			if c.want == "" && all != "" || !strings.Contains(all, c.want) {
				t.Errorf("warnings %q; want %q", all, c.want)
			}
		})
	}
}
