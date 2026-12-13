package main

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// oneDirFixture is a service directory as a client given -d DIR sees
// it, when the daemon's search path has more: the native services r1..r5
// are here, and the real descriptions r1.service..r5.service, services
// of their own, are in a directory the client was not told of.
func oneDirFixture(t *testing.T) (sd string, exists func(rel string) bool) {
	t.Helper()
	sd = t.TempDir()
	os.WriteFile(filepath.Join(sd, "boot"), []byte("type = internal\nwaits-for.d = boot.d\n"), 0o644)
	os.MkdirAll(filepath.Join(sd, "boot.d"), 0o755)
	for _, n := range []string{"r1", "r3", "r4", "r5"} {
		os.WriteFile(filepath.Join(sd, n), []byte("type = internal\n"), 0o644)
	}
	os.Symlink(os.DevNull, filepath.Join(sd, "r1.service"))
	os.Symlink("../r3.service", filepath.Join(sd, "boot.d", "r3.service"))
	os.Symlink("../r5.service", filepath.Join(sd, "boot.d", "r5.service"))
	return sd, func(rel string) bool { _, err := os.Lstat(filepath.Join(sd, rel)); return err == nil }
}

// A client that knows one directory of the search path (-d DIR, and no
// daemon to tell the rest) cannot tell whether NAME.service is another
// name of NAME or a service whose description is elsewhere. It changes
// only the link of the name typed: taking the suffix off, unmask r1
// deleted the mask of the service r1.service, disable r5 its enable
// link, and mask r4.service was refused or masked r4.
func TestOneDirectoryChangesOnlyTheNameTyped(t *testing.T) {
	sd, exists := oneDirFixture(t)
	oldDirs, oldWhole := maskSearchDirs, searchPathWhole
	maskSearchDirs, searchPathWhole = []string{sd}, false
	t.Cleanup(func() { maskSearchDirs, searchPathWhole = oldDirs, oldWhole })

	if err := cmdUnmask(sd, "r1"); err != nil || !exists("r1.service") {
		t.Errorf("unmask r1: %v; the link r1.service kept: %v", err, exists("r1.service"))
	}
	if err := cmdMask(sd, "r4.service"); err != nil || !exists("r4.service") {
		t.Errorf("mask r4.service: %v; link r4.service made: %v", err, exists("r4.service"))
	}
	if err := cmdMask(sd, "r6.service"); err != nil || !exists("r6.service") || exists("r6") {
		t.Errorf("mask r6.service: %v; link r6.service %v, r6 %v", err, exists("r6.service"), exists("r6"))
	}
	if err := cmdMask(sd, "tq@b.service"); err != nil || !exists("tq@b.service") || exists("tq@b") {
		t.Errorf("mask tq@b.service: %v; link tq@b.service %v, tq@b %v", err, exists("tq@b.service"), exists("tq@b"))
	}
	if got := offlineName(sd, "r5.service"); got != "r5.service" {
		t.Errorf("offline, the name acted on for r5.service is %q", got)
	}
	if err := offlineDisable(sd, "", "r5"); err != nil || !exists("boot.d/r5.service") {
		t.Errorf("disable r5: %v; the link boot.d/r5.service kept: %v", err, exists("boot.d/r5.service"))
	}
	if err := offlineEnable(sd, "", "r3"); err != nil || !exists("boot.d/r3") || !exists("boot.d/r3.service") {
		t.Errorf("enable r3: %v; link r3 made %v, r3.service kept %v", err, exists("boot.d/r3"), exists("boot.d/r3.service"))
	}
	// Reading, the suffix name is still taken for the service's.
	if word, _, _ := isEnabledVerdict([]string{sd}, "", "r1"); word != "masked" {
		t.Errorf("is-enabled r1 beside the link r1.service: %q, want masked (read as its mask)", word)
	}
}

// Offline, with no -d, the client knows the whole default path, and
// looks at all of it: a real description X.service in a later directory
// makes X.service a service of its own, and its enable link in the
// first directory is not X's. Only the first directory was looked at,
// and disable -o X removed the link.
func TestOfflineLooksAtTheWholePath(t *testing.T) {
	sd, exists := oneDirFixture(t)
	lib := t.TempDir()
	for _, n := range []string{"r3.service", "r5.service", "tq"} {
		os.WriteFile(filepath.Join(lib, n), []byte("type = internal\n"), 0o644)
	}
	oldDirs := maskSearchDirs
	maskSearchDirs = []string{sd, lib}
	t.Cleanup(func() { maskSearchDirs = oldDirs })

	if got := offlineName(sd, "r5.service"); got != "r5.service" {
		t.Errorf("offline, r5.service (described in a later directory) is taken for %q", got)
	}
	if got := offlineName(sd, "r4.service"); got != "r4" {
		t.Errorf("offline, r4.service (no such description) is taken for %q, want r4", got)
	}
	if got := offlineName(sd, "tq@b.service"); got != "tq@b.service" {
		t.Errorf("offline, tq@b.service (tq a native template in a later directory) is taken for %q", got)
	}
	if err := offlineDisable(sd, "", "r5"); err != nil || !exists("boot.d/r5.service") {
		t.Errorf("disable r5: %v; the link boot.d/r5.service kept: %v", err, exists("boot.d/r5.service"))
	}
	if err := offlineEnable(sd, "", "r3"); err != nil || !exists("boot.d/r3") {
		t.Errorf("enable r3: %v; link r3 made %v", err, exists("boot.d/r3"))
	}
}

// With -d DIR the daemon is asked for its search path, and the answer
// is used only when DIR is one of its directories: then a real
// description in another of them is seen. A daemon that loads from
// elsewhere says nothing about DIR (a tree being built in a chroot).
func TestLearnSearchPathFromTheDaemon(t *testing.T) {
	sd, exists := oneDirFixture(t)
	lib := t.TempDir()
	os.WriteFile(filepath.Join(lib, "r5.service"), []byte("type = internal\n"), 0o644)
	answer := func(dirs ...string) net.Conn {
		client, server := net.Pipe()
		t.Cleanup(func() { client.Close(); server.Close() })
		go func() {
			if _, _, err := control.ReadPacket(server); err != nil {
				return
			}
			buf := binary.LittleEndian.AppendUint16(nil, uint16(len(dirs)))
			for _, d := range dirs {
				buf = binary.LittleEndian.AppendUint16(buf, uint16(len(d)))
				buf = append(buf, d...)
			}
			control.WritePacket(server, control.RplyServiceDscDir, buf)
		}()
		return client
	}
	oldDirs, oldWhole, oldDaemon := maskSearchDirs, searchPathWhole, daemonPathDirs
	t.Cleanup(func() { maskSearchDirs, searchPathWhole, daemonPathDirs = oldDirs, oldWhole, oldDaemon })

	maskSearchDirs, searchPathWhole, daemonPathDirs = []string{sd}, false, nil
	learnSearchPath(sd, answer("/etc/slinit.d", "/lib/slinit.d"))
	if searchPathWhole || daemonPathDirs != nil {
		t.Fatalf("a daemon that does not load from %s was believed: whole %v, dirs %v", sd, searchPathWhole, daemonPathDirs)
	}

	learnSearchPath(sd, answer(sd, lib))
	if !searchPathWhole {
		t.Fatal("the daemon's path, which holds the directory given, was not taken")
	}
	// r5.service is a service of its own (described in lib): its link stays.
	if err := offlineDisable(sd, "", offlineName(sd, "r5")); err != nil || !exists("boot.d/r5.service") {
		t.Errorf("disable r5: %v; the link boot.d/r5.service kept: %v", err, exists("boot.d/r5.service"))
	}
	// r3.service is described nowhere: the link is r3's, and goes.
	if err := offlineDisable(sd, "", offlineName(sd, "r3.service")); err != nil || exists("boot.d/r3.service") {
		t.Errorf("disable r3.service: %v; the link boot.d/r3.service left: %v", err, exists("boot.d/r3.service"))
	}
	if word, _, _ := isEnabledVerdict([]string{sd}, "", "r5"); word != "disabled" {
		t.Errorf("is-enabled r5, whose r5.service link is another service's: %q", word)
	}
}
