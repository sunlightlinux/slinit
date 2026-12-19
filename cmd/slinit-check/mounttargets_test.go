package main

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/config"
)

func TestCheckMountTargets(t *testing.T) {
	// A directory the "service user" owns: the test's own user, named
	// by number so that no passwd entry is needed. Root's run of the
	// test has no such user to offer.
	me := strconv.Itoa(os.Getuid())
	mine := t.TempDir()

	for _, c := range []struct {
		name string
		desc config.ServiceDescription
		want []string // each warning must name one of these, in order
	}{
		{"tmpfs below the state directory",
			config.ServiceDescription{RunAs: "app", StateDirs: []string{"app"},
				TemporaryFileSystem: []string{"/var/lib/app/tmp:size=1m"}},
			[]string{"temporary-filesystem /var/lib/app/tmp lies below /var/lib/app"}},
		{"bind destination below the runtime directory, dynamic user",
			config.ServiceDescription{DynamicUser: true, RuntimeDirs: []string{"app"},
				BindPaths: []string{"/srv/data:/run/app/data"}},
			[]string{"bind-paths /run/app/data lies below /run/app"}},
		{"bind source and the other settings below the cache directory",
			config.ServiceDescription{RunAs: "app:app", CacheDirs: []string{"app"},
				BindReadOnlyPaths: []string{"-/var/cache/app/x:/mnt"},
				ReadWritePaths:    []string{"-/var/cache/app/rw"},
				InaccessiblePaths: []string{"/var/cache/app/secret"},
				NoExecPaths:       []string{"/var/cache/app/ne"}},
			[]string{"bind-read-only-paths source /var/cache/app/x", "read-write-paths /var/cache/app/rw",
				"inaccessible-paths /var/cache/app/secret", "no-exec-paths /var/cache/app/ne"}},
		{"the state directory itself, and paths elsewhere",
			config.ServiceDescription{RunAs: "app", StateDirs: []string{"app"},
				ReadOnlyPaths:       []string{"/var/lib/app"},
				TemporaryFileSystem: []string{"/var/lib/application"},
				BindPaths:           []string{"/srv/data:/mnt/data"}},
			nil},
		{"a service running as root",
			config.ServiceDescription{StateDirs: []string{"app"},
				TemporaryFileSystem: []string{"/var/lib/app/tmp"}},
			nil},
		{"run-as root by name",
			config.ServiceDescription{RunAs: "root", StateDirs: []string{"app"},
				TemporaryFileSystem: []string{"/var/lib/app/tmp"}},
			nil},
	} {
		var buf bytes.Buffer
		old := stderr
		stderr = util.EscapeWriter{W: &buf}
		got := checkMountTargets(&c.desc, "t")
		stderr = old
		if got != len(c.want) {
			t.Errorf("%s: %d warnings, want %d\n%s", c.name, got, len(c.want), buf.String())
			continue
		}
		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		for i, w := range c.want {
			if !strings.Contains(lines[i], w) {
				t.Errorf("%s: warning %d is %q, want it to name %q", c.name, i, lines[i], w)
			}
		}
	}

	if os.Getuid() == 0 {
		return
	}
	var buf bytes.Buffer
	old := stderr
	stderr = util.EscapeWriter{W: &buf}
	got := checkMountTargets(&config.ServiceDescription{RunAs: me,
		TemporaryFileSystem: []string{mine + "/tmp", "/usr/share/none"}}, "t")
	stderr = old
	if got != 1 || !strings.Contains(buf.String(), "temporary-filesystem "+mine+"/tmp lies below ") ||
		!strings.Contains(buf.String(), "uid "+me) {
		t.Errorf("a target below a directory the user owns: %d warnings\n%s", got, buf.String())
	}
}
