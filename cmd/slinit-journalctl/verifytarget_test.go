package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
	"github.com/sunlightlinux/slinit/pkg/journald"
	"github.com/sunlightlinux/slinit/pkg/machine"
)

// sealedJournal writes a binary journal of one entry into dir, sealed with
// the key saved at keyPath, which is made on first use.
func sealedJournal(t *testing.T, dir, keyPath string) {
	t.Helper()
	key, err := journalbin.LoadFSSKey(keyPath)
	if err != nil {
		if key, err = journalbin.NewFSSKey(1795260000e6, 0); err != nil {
			t.Fatal(err)
		}
		if err := journalbin.SaveFSSKey(keyPath, key); err != nil {
			t.Fatal(err)
		}
	}
	sink, err := journald.NewBinarySink(journald.BinarySinkOptions{Dir: dir, BootID: testBoot1, FSSKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.Handle(&journal.Event{BootID: testBoot1, Ts: 1795260900e9, Mts: 1e9, Msg: "secret-line", Unit: "u"}); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
}

// verifyOutput runs a query and returns its standard output.
func verifyOutput(t *testing.T, opts options) (string, error) {
	t.Helper()
	return captureStdout(t, func() error { return runQuery(opts) })
}

// -M NAME --verify checked this host's journal and passed.
func TestVerifyMachine(t *testing.T) {
	prev := machine.Dir()
	machine.SetDir(t.TempDir())
	defer machine.SetDir(prev)
	host, hostKey := t.TempDir(), filepath.Join(t.TempDir(), "host")
	sealedJournal(t, host, hostKey)
	old := listBootsJournalDirs
	listBootsJournalDirs = []string{host}
	defer func() { listBootsJournalDirs = old }()

	root, key := t.TempDir(), filepath.Join(t.TempDir(), "key")
	if err := machine.Register(machine.Machine{Name: "c1", PID: os.Getpid(), Root: root}); err != nil {
		t.Fatal(err)
	}
	opts := options{verify: true, machineTarget: "c1", fssKeyPath: hostKey}
	if out, err := verifyOutput(t, opts); err == nil || !strings.Contains(err.Error(), "no binary journal files in the container") {
		t.Errorf("a container without a journal: %q, %v", out, err)
	}
	dir := filepath.Join(root, "var/log/slinit-journal")
	sealedJournal(t, dir, key)
	opts.fssKeyPath = key
	out, err := verifyOutput(t, opts)
	if err != nil || strings.Count(out, ": OK") != 1 || !strings.Contains(out, "c1:"+dir) {
		t.Errorf("the container's journal: %q, %v", out, err)
	}
	opts.fssKeyPath = ""
	if out, err := verifyOutput(t, opts); err == nil || !strings.Contains(err.Error(), "container's key") {
		t.Errorf("without a key: %q, %v", out, err)
	}
	opts.fssKeyPath, opts.namespace = key, "x"
	if out, err := verifyOutput(t, opts); err == nil {
		t.Errorf("a namespace of the container passed: %q", out)
	}

	// One registered without its root, whose process is not in another.
	if err := machine.Register(machine.Machine{Name: "c2", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	opts = options{verify: true, machineTarget: "c2", fssKeyPath: hostKey}
	if out, err := verifyOutput(t, opts); err == nil || !strings.Contains(err.Error(), "this host's") {
		t.Errorf("a machine in this host's root: %q, %v", out, err)
	}
}

// A file of a container that has become a link since it was listed is not
// followed.
func TestVerifyForeignLink(t *testing.T) {
	dir, key := t.TempDir(), filepath.Join(t.TempDir(), "key")
	sealedJournal(t, dir, key)
	files, err := journalFilesUnder(dir)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	link := filepath.Join(t.TempDir(), "l.journal")
	if err := os.Symlink(files[0], link); err != nil {
		t.Fatal(err)
	}
	opts := options{verify: true, sourceFile: link, fssKeyPath: key}
	if _, err := captureStdout(t, func() error { return runVerify(opts) }); err != nil {
		t.Errorf("a link on this host: %v", err)
	}
	opts.foreignDir = true
	if _, err := captureStdout(t, func() error { return runVerify(opts) }); err == nil {
		t.Error("a link in a container was followed")
	}
}

// --image FILE --verify printed the journal and exited 0.
func TestVerifyImage(t *testing.T) {
	dir, key := t.TempDir(), filepath.Join(t.TempDir(), "key")
	sealedJournal(t, dir, key)
	opts := options{verify: true, directory: dir, foreignDir: true, fssKeyPath: key}
	out, err := captureStdout(t, func() error { return runImageJournal(opts) })
	if err != nil || !strings.Contains(out, ": OK") || strings.Contains(out, "secret-line") {
		t.Errorf("%q, %v", out, err)
	}
}

// --user --verify checked the system's journal.
func TestVerifyUser(t *testing.T) {
	host, key := t.TempDir(), filepath.Join(t.TempDir(), "key")
	sealedJournal(t, host, key)
	old := listBootsJournalDirs
	listBootsJournalDirs = []string{host}
	defer func() { listBootsJournalDirs = old }()
	opts := options{verify: true, userMode: true, fssKeyPath: key}
	if out, err := verifyOutput(t, opts); err == nil || !strings.Contains(err.Error(), "user's slinit") {
		t.Errorf("--user: %q, %v", out, err)
	}
	opts.systemMode = true
	if out, err := verifyOutput(t, opts); err != nil || !strings.Contains(out, ": OK") {
		t.Errorf("--user --system: %q, %v", out, err)
	}
}

// --verify --file="$UNSET" checked the system's journal and could pass.
func TestVerifyEmptyArgument(t *testing.T) {
	for _, args := range [][]string{
		{"--file="}, {"--file", ""}, {"-i", ""}, {"--file=x.journal", "--file="},
		{"--directory="}, {"-D", ""}, {"-M", ""}, {"--machine="}, {"--root="}, {"--image="},
	} {
		for _, with := range [][]string{append([]string{"--verify"}, args...), append(args[:len(args):len(args)], "--verify")} {
			if _, err := parseArgs(with); err == nil || !strings.Contains(err.Error(), "empty argument") {
				t.Errorf("%q: %v", with, err)
			}
		}
		if _, err := parseArgs(args); err != nil {
			t.Errorf("%q without --verify: %v", args, err)
		}
	}
	if _, err := parseArgs([]string{"--verify", "--namespace=", "--file=x"}); err != nil {
		t.Error(err)
	}
}
