package fstab

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseHappyPath(t *testing.T) {
	in := `# comment line
/dev/sda1  /            ext4  defaults,noatime  0 1
/dev/sda2  none         swap  sw                0 0
UUID=abc   /home        ext4  rw,relatime       0 2
tmpfs      /tmp         tmpfs mode=1777         0 0
`
	entries, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("len=%d", len(entries))
	}
	if entries[0].Spec != "/dev/sda1" || entries[0].File != "/" ||
		entries[0].VFSType != "ext4" || entries[0].MntOps != "defaults,noatime" ||
		entries[0].Freq != 0 || entries[0].PassNo != 1 {
		t.Errorf("entry 0: %+v", entries[0])
	}
	if entries[2].Spec != "UUID=abc" || entries[2].PassNo != 2 {
		t.Errorf("entry 2: %+v", entries[2])
	}
}

func TestParseSkipsBlankAndComment(t *testing.T) {
	in := `

# hash-only line
    # indented comment
/dev/sda1 /boot ext4 defaults 0 2

`
	entries, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("len=%d", len(entries))
	}
}

func TestParseFourAndFiveFields(t *testing.T) {
	in := `/dev/sda1 / ext4 defaults
/dev/sda2 /home ext4 defaults 1
`
	entries, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].Freq != 0 || entries[0].PassNo != 0 {
		t.Errorf("entry 0 defaults: %+v", entries[0])
	}
	if entries[1].Freq != 1 || entries[1].PassNo != 0 {
		t.Errorf("entry 1: %+v", entries[1])
	}
}

// TestParseSkipsBadLines: one malformed line used to fail the whole
// table, so a typo in /etc/fstab hid every mount from the tools that
// read it. util-linux warns and skips the line; so does Parse.
func TestParseSkipsBadLines(t *testing.T) {
	in := "/dev/sda1 /\n" +
		"a b c d e f g\n" +
		"/dev/sda2 /x ext4 defaults zero 0\n" +
		"/dev/sda3 /y ext4 defaults 0 two\n" +
		"/dev/sda4 /home ext4 defaults 0 2\n"
	entries, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatalf("a bad line failed the whole file: %v", err)
	}
	if len(entries) != 1 || entries[0].File != "/home" {
		t.Errorf("entries = %+v, want only /home", entries)
	}
}

// TestParseLongLine: /proc/mounts goes through Parse too, and an
// overlay with many lower layers writes one line past bufio's 64 KiB
// default, which made the whole mount table unreadable.
func TestParseLongLine(t *testing.T) {
	lower := strings.Repeat("/var/lib/layers/0123456789abcdef:", 4000)
	in := "overlay /merged overlay rw,lowerdir=" + lower + "/base 0 0\n" +
		"/dev/sda1 / ext4 rw 0 0\n"
	entries, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatalf("a %d-byte line failed the parse: %v", len(in), err)
	}
	if len(entries) != 2 || entries[0].File != "/merged" || entries[1].File != "/" {
		t.Errorf("got %d entries, want /merged and /", len(entries))
	}
}

func TestParseUnescape(t *testing.T) {
	// Space in mountpoint: /mnt/my\040drive
	in := "/dev/sdb1 /mnt/my\\040drive ext4 defaults 0 0\n"
	entries, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].File != "/mnt/my drive" {
		t.Errorf("unescape failed: %q", entries[0].File)
	}
}

func TestFindByFile(t *testing.T) {
	entries := []Entry{
		{Spec: "/dev/a", File: "/"},
		{Spec: "/dev/b", File: "/home"},
	}
	if got := FindByFile(entries, "/home"); got == nil || got.Spec != "/dev/b" {
		t.Errorf("FindByFile(/home) = %+v", got)
	}
	if got := FindByFile(entries, "/nope"); got != nil {
		t.Errorf("FindByFile(nope) = %+v, want nil", got)
	}
}

func TestOptionsSplitsAndTrims(t *testing.T) {
	e := Entry{MntOps: "rw, noatime,  nosuid"}
	got := e.Options()
	want := []string{"rw", "noatime", "nosuid"}
	if len(got) != len(want) {
		t.Fatalf("len mismatch: %v vs %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("Options[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if e2 := (Entry{}); e2.Options() != nil {
		t.Errorf("empty Options should be nil")
	}
}

func TestReadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fstab")
	if err := os.WriteFile(path, []byte("/dev/sda1 / ext4 defaults 0 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].File != "/" {
		t.Errorf("read: %+v", entries)
	}
}

// What libmount accepts (measured with findmnt --fstab of util-linux
// 2.40 on these lines): anything after the sixth field is ignored, a
// trailing comment included, and a line with three fields is an entry
// with no options. Both kinds of line were dropped.
func TestParseTrailingFieldsAndThreeFields(t *testing.T) {
	in := `/dev/a /a ext4 defaults 0 1 # the root
/dev/b /b ext4 defaults 0 2 extra more
/dev/f /f ext4
/dev/g /g
/dev/d /d ext4 defaults x 2
`
	entries, err := Parse(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprintf("%s %s %q %d %d", e.File, e.VFSType, e.MntOps, e.Freq, e.PassNo))
	}
	want := []string{`/a ext4 "defaults" 0 1`, `/b ext4 "defaults" 0 2`, `/f ext4 "" 0 0`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("entries\n%v\nwant\n%v", got, want)
	}
}

// Blanks and tabs alone end a field: other white space is part of a name,
// which /proc/mounts does not escape.
func TestParseNameWithOtherWhiteSpace(t *testing.T) {
	got, err := Parse(strings.NewReader("t\t/mnt/no\u00a0break  tmpfs rw 0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].File != "/mnt/no\u00a0break" || got[0].VFSType != "tmpfs" || got[0].MntOps != "rw" {
		t.Errorf("got %+v", got)
	}
}
