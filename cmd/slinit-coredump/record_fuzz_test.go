package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/coredump"
)

// FuzzCrashRecord gives a crashing process, any user's, every byte in its
// name, command line, working directory and host name. The files keep to the
// storage directory, the log line is one line, and the record gives the bytes
// back.
func FuzzCrashRecord(f *testing.F) {
	f.Add("sh", "sh -c true", "/home/u", "host", uint32(1000))
	f.Add("../../etc/x", "a\x00b\n<2>forged", "/tmp/\xff\\x41\\", "h\nMESSAGE=x", uint32(0))
	f.Add(".#core.", strings.Repeat("\x01", 300), `\\x`, "\xf0\x9f", uint32(4294967294))
	f.Add("", "", "", "", uint32(1))
	dir := f.TempDir()
	dirfd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { unix.Close(dirfd) })
	f.Fuzz(func(t *testing.T, comm, cmdline, cwd, hostname string, uid uint32) {
		comm, cmdline, cwd = bound(comm, maxComm), bound(cmdline, maxCmdline), bound(cwd, maxLink)
		rec := coredump.Record{
			PID: 7, UID: uid, Signal: 11, SignalName: "SIGSEGV", Timestamp: 1, BootID: "b",
			Hostname: coredump.Escape(bound(hostname, 256)),
			Comm:     coredump.Escape(comm),
			Cmdline:  coredump.Escape(cmdline),
			Cwd:      coredump.Escape(cwd),
		}
		rec.Message = message(&rec)
		for _, c := range []byte(rec.Message) {
			if c < ' ' || c >= 0x7f {
				t.Fatalf("log line %q", rec.Message)
			}
		}
		stem := coreName(comm, uid, "b", 7, 1)
		if len(stem) > 200 || strings.ContainsAny(stem, "/\x00\n") || !strings.HasPrefix(stem, "core.") || strings.Count(stem, ".") != 5 {
			t.Fatalf("file name %q", stem)
		}
		if name := strings.Split(stem, ".")[1]; !strings.Contains(rec.Message, "("+name+")") {
			t.Fatalf("the core of %q, in the log %q", name, rec.Message)
		}
		final := stem + coredump.RecordSuffix
		if err := writeRecord(dirfd, final, &rec, uid, false); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(filepath.Join(dir, final))
		got, err := coredump.ReadRecord(filepath.Join(dir, final))
		if err != nil {
			t.Fatal(err)
		}
		if *got != rec {
			t.Fatalf("%+v, read back %+v", rec, *got)
		}
		for _, s := range [][2]string{{got.Comm, comm}, {got.Cmdline, cmdline}, {got.Cwd, cwd}, {got.Hostname, bound(hostname, 256)}} {
			if u := coredump.Unescape(s[0]); u != s[1] {
				t.Fatalf("%q read back as %q", s[1], u)
			}
		}
	})
}
