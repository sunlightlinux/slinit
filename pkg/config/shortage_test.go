package config

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// What is loaded when slinit has no descriptor left to read with: nothing,
// rather than half of it.

func noDescriptor(path string) error {
	return &os.PathError{Op: "open", Path: path, Err: syscall.EMFILE}
}

// A drop-in directory that cannot be listed fails the load, as a drop-in
// that cannot be read does, and a reload leaves the service as it was. It
// was skipped, with whatever the drop-ins confine the service by.
func TestUnreadableDropinDirectoryFailsTheLoad(t *testing.T) {
	root := t.TempDir()
	writeTree(t, filepath.Join(root, "web.service"), "[Service]\nExecStart=/usr/bin/web\n")
	dropins := filepath.Join(root, "web.service.d")
	writeTree(t, filepath.Join(dropins, "10-confine.conf"), "[Service]\nNoNewPrivileges=yes\n")
	// Not a directory: no drop-ins, as before.
	writeTree(t, filepath.Join(root, "service.d"), "")

	ss := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(ss, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{root})
	ss.SetLoader(dl)
	svc, err := dl.LoadService("web")
	if err != nil {
		t.Fatal(err)
	}
	before := service.RenderShow(svc)
	if !strings.Contains(before, "NoNewPrivileges=yes") {
		t.Fatalf("the drop-in was not applied:\n%s", before)
	}

	t.Cleanup(func() { readDropinDir = os.ReadDir })
	readDropinDir = func(dir string) ([]os.DirEntry, error) {
		if dir == dropins {
			return nil, noDescriptor(dir)
		}
		return os.ReadDir(dir)
	}
	if _, err := dl.ReloadService(svc); err == nil || !strings.Contains(err.Error(), dropins) {
		t.Errorf("reload: error %v, want one naming %s", err, dropins)
	}
	if after := service.RenderShow(ss.FindService("web", false)); after != before {
		t.Errorf("the failed reload changed the service:\n%s\nwas\n%s", after, before)
	}
}

// A group database that cannot be read is no reason to take the groups
// away from a service: the load fails. A group that does not exist is
// skipped as before.
func TestUnreadableGroupDatabaseFailsTheLoad(t *testing.T) {
	root := t.TempDir()
	writeTree(t, filepath.Join(root, "web"), "type = process\ncommand = /bin/true\nrun-as = 1000:1000\nsupplementary-groups = video nosuch 4242\n")
	var dbErr error
	t.Cleanup(func() { lookupGroup, lookupGroupID = user.LookupGroup, user.LookupGroupId })
	lookupGroup = func(name string) (*user.Group, error) {
		if dbErr == nil && name == "video" {
			return &user.Group{Gid: "39", Name: name}, nil
		}
		if dbErr == nil {
			return nil, user.UnknownGroupError(name)
		}
		return nil, dbErr
	}
	lookupGroupID = func(id string) (*user.Group, error) {
		if dbErr == nil {
			return nil, user.UnknownGroupIdError(id)
		}
		return nil, dbErr
	}
	ss := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(ss, []string{root})
	ss.SetLoader(dl)
	svc, err := dl.LoadService("web")
	if err != nil {
		t.Fatal(err)
	}
	gids, err := resolveSupplementaryGroups("web", []string{"video", "nosuch", "4242"})
	if err != nil || len(gids) != 2 || gids[0] != 39 || gids[1] != 4242 {
		t.Errorf("groups %v, error %v; want [39 4242]", gids, err)
	}
	dbErr = noDescriptor("/etc/group")
	if _, err := dl.ReloadService(svc); err == nil || !strings.Contains(err.Error(), "supplementary-groups") {
		t.Errorf("reload: error %v, want one naming supplementary-groups", err)
	}
	// A number is its own answer.
	if gids, err := resolveSupplementaryGroups("web", []string{"4242"}); err != nil || len(gids) != 1 {
		t.Errorf("a numeric group: %v, %v", gids, err)
	}
}

// An init.d script that could not be looked at is not a missing one, which
// a waits-for.d entry may be.
func TestUnreadableInitDScriptIsNotMissing(t *testing.T) {
	root := t.TempDir()
	initd := filepath.Join(root, "init.d")
	writeTree(t, filepath.Join(initd, "old"), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(initd, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTree(t, filepath.Join(root, "waits", "old"), "")
	writeTree(t, filepath.Join(root, "slinit.d", "boot"), "type = internal\nwaits-for.d = "+filepath.Join(root, "waits")+"\n")
	ss := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(ss, []string{filepath.Join(root, "slinit.d")})
	dl.SetInitDDirs([]string{initd})
	ss.SetLoader(dl)
	t.Cleanup(func() { openInitDScript = openConfigFile })
	openInitDScript = func(path string) (*os.File, error) { return nil, noDescriptor(path) }
	if _, err := dl.LoadService("boot"); err == nil || !strings.Contains(err.Error(), "old") {
		t.Errorf("error %v, want one naming old", err)
	}
	openInitDScript = openConfigFile
	if _, err := dl.LoadService("boot"); err != nil {
		t.Errorf("once it can be read: %v", err)
	}
}
