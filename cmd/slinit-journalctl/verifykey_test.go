package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journalbin"
)

// --verify read the key file and never the key of --verify-key: the command
// that --setup-keys prints for another host did not work there, and where
// that host has a key file of its own, its key was taken.
func TestVerifyKeyIsUsed(t *testing.T) {
	dir := t.TempDir()
	setup := func(name string) (key *journalbin.FSSKey, printed string) {
		t.Helper()
		var out bytes.Buffer
		if err := runSetupKeys(options{fssKeyPath: dir + "/" + name, fssInterval: 7 * time.Minute}, &out); err != nil {
			t.Fatal(err)
		}
		key, err := journalbin.LoadFSSKey(dir + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, ok := strings.Cut(out.String(), "--verify-key=")
		if !ok {
			t.Fatalf("no --verify-key= in %q", out.String())
		}
		return key, strings.Fields(rest)[0]
	}
	key, printed := setup("sealing")
	_, other := setup("other")

	path := dir + "/a.journal"
	w, err := journalbin.NewWriterWithOptions(path, journalbin.WriterOptions{FSSKey: key, TagEvery: 1})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixNano()
	for i := range int64(3) {
		if _, err := w.Append(&journal.Event{Ts: now + i*int64(time.Hour), Msg: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	stdout := os.Stdout
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	os.Stdout = null
	defer func() { os.Stdout = stdout }()

	for _, c := range []struct {
		name, key, file string
		ok              bool
	}{
		{"no key file", printed, dir + "/none", true},
		{"before the key file", printed, dir + "/other", true},
		{"another key", other, dir + "/sealing", false},
		{"a key cut short", printed[:40], dir + "/sealing", false},
		{"not base64", "not a key", dir + "/sealing", false},
		{"the key file alone", "", dir + "/sealing", true},
	} {
		err := runVerify(options{sourceFile: path, verifyKey: c.key, fssKeyPath: c.file})
		if (err == nil) != c.ok {
			t.Errorf("%s: %v, want success %v", c.name, err, c.ok)
		}
	}
}
