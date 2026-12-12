package process

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestListenFDNames(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stored   []string
		nSock    int
		sockName []string
		open     []string
		want     string
		wantSet  bool
	}{
		{name: "sockets without names", nSock: 2, wantSet: false},
		{name: "nothing at all", wantSet: false},
		{name: "one name for every socket", nSock: 3, sockName: []string{"web"}, want: "web:web:web", wantSet: true},
		{name: "one name per socket", nSock: 2, sockName: []string{"http", "https"}, want: "http:https", wantSet: true},
		{name: "store first, then sockets", stored: []string{"old"}, nSock: 2, sockName: []string{"a", "b"},
			want: "old:a:b", wantSet: true},
		{name: "store with unnamed sockets", stored: []string{"old"}, nSock: 2, want: "old::", wantSet: true},
		// open-file names go after the sockets, where their fds are: they
		// used to be appended straight after the store's, which put an
		// open-file name on the first socket's fd.
		{name: "open-file after unnamed sockets", nSock: 1, open: []string{"cfg"}, want: ":cfg", wantSet: true},
		{name: "everything", stored: []string{"s1", "s2"}, nSock: 2, sockName: []string{"l"}, open: []string{"f"},
			want: "s1:s2:l:l:f", wantSet: true},
		{name: "a count that fits neither form names nothing", nSock: 3, sockName: []string{"a", "b"},
			want: "::", wantSet: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := listenFDNames(tc.stored, tc.nSock, tc.sockName, tc.open)
			if ok != tc.wantSet || got != tc.want {
				t.Errorf("listenFDNames = %q, %v; want %q, %v", got, ok, tc.want, tc.wantSet)
			}
		})
	}
}

// The names reach the service, and each one sits on the fd it names:
// an fd-store entry, two listeners and an open-file, all at once. The
// child reports what each of fds 3..6 is, so a name shifted by one fd
// shows up as a mismatch rather than a count that happens to agree.
func TestListenFDNamesMatchTheirDescriptors(t *testing.T) {
	dir := t.TempDir()

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()

	var socks []*os.File
	for _, n := range []string{"a.sock", "b.sock"} {
		ln, err := net.Listen("unix", filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		f, err := ln.(*net.UnixListener).File()
		ln.Close()
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		socks = append(socks, f)
	}
	cfg := filepath.Join(dir, "cfg")
	if err := os.WriteFile(cfg, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "out")
	p := ExecParams{
		StoredFDs:      []FDStoreEntry{{Name: "stored", File: pr}},
		SocketFD:       socks[0],
		ExtraSocketFDs: socks[1:],
		SocketFDNames:  []string{"first", "second"},
		OpenFiles:      []OpenFileEntry{{Path: cfg, FDName: "config", Options: "read-only"}},
		Command: []string{"/bin/sh", "-c",
			`{ for i in 3 4 5 6; do readlink /proc/$$/fd/$i; done; echo "$LISTEN_FDS"; echo "$LISTEN_FDNAMES"; } > ` + out},
	}
	_, ch, err := StartProcess(p)
	if err != nil {
		t.Fatalf("StartProcess: %v", err)
	}
	<-ch
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 6 {
		t.Fatalf("child output:\n%s", b)
	}
	inode := func(f *os.File) uint64 {
		var st unix.Stat_t
		if err := unix.Fstat(int(f.Fd()), &st); err != nil {
			t.Fatal(err)
		}
		return st.Ino
	}
	want := []string{
		fmt.Sprintf("pipe:[%d]", inode(pr)),
		fmt.Sprintf("socket:[%d]", inode(socks[0])),
		fmt.Sprintf("socket:[%d]", inode(socks[1])),
		cfg,
	}
	for i, w := range want {
		if lines[i] != w {
			t.Errorf("fd %d is %q, want %q", 3+i, lines[i], w)
		}
	}
	if lines[4] != "4" {
		t.Errorf("LISTEN_FDS=%q, want 4", lines[4])
	}
	if lines[5] != "stored:first:second:config" {
		t.Errorf("LISTEN_FDNAMES=%q, want stored:first:second:config", lines[5])
	}
}

// The connection caps reach slinit-inetd as its flags, and only when
// set, so its own defaults (64, no per-source cap) apply otherwise.
func TestInetdArgs(t *testing.T) {
	for _, tc := range []struct {
		total, perSrc int
		want          string
	}{
		{0, 0, "/sbin/slinit-inetd --"},
		{10, 0, "/sbin/slinit-inetd --max-concurrent=10 --"},
		{0, 2, "/sbin/slinit-inetd --max-per-source=2 --"},
		{10, 2, "/sbin/slinit-inetd --max-concurrent=10 --max-per-source=2 --"},
	} {
		got := strings.Join(inetdArgs(ExecParams{InetdPath: "/sbin/slinit-inetd",
			SocketMaxConnections: tc.total, SocketMaxPerSource: tc.perSrc}), " ")
		if got != tc.want {
			t.Errorf("caps %d/%d: %q, want %q", tc.total, tc.perSrc, got, tc.want)
		}
	}
	// socket-accept-fds: stdio is the helper's default and not passed.
	for fds, want := range map[string]string{
		"":           "/sbin/slinit-inetd --",
		"stdio":      "/sbin/slinit-inetd --",
		"listen-fds": "/sbin/slinit-inetd --fds=listen-fds --",
	} {
		p := ExecParams{InetdPath: "/sbin/slinit-inetd", SocketAcceptFDs: fds}
		if got := strings.Join(inetdArgs(p), " "); got != want {
			t.Errorf("socket-accept-fds %q: %q, want %q", fds, got, want)
		}
	}
	p := ExecParams{InetdPath: "/sbin/slinit-inetd", SocketMaxConnections: 3, SocketAcceptFDs: "listen-fds"}
	if got, want := strings.Join(inetdArgs(p), " "), "/sbin/slinit-inetd --max-concurrent=3 --fds=listen-fds --"; got != want {
		t.Errorf("caps with socket-accept-fds: %q, want %q", got, want)
	}
}
