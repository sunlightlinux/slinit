package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// auxv64 builds a 64-bit auxiliary vector from type/value pairs.
func auxv64(pairs ...uint64) []byte {
	var b []byte
	for _, v := range pairs {
		b = binary.NativeEndian.AppendUint64(b, v)
	}
	return b
}

func auxv32(pairs ...uint32) []byte {
	var b []byte
	for _, v := range pairs {
		b = binary.NativeEndian.AppendUint32(b, v)
	}
	return b
}

const plainStatus = "Name:\tcat\nUid:\t1000\t1000\t1000\t1000\nGid:\t100\t100\t100\t100\n" +
	"CapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\n"

// ids is an auxiliary vector with the exec-time identity; 64-bit.
func ids(secure, uid, euid, gid, egid uint64) []byte {
	return auxv64(6, 4096, 23, secure, 11, uid, 12, euid, 13, gid, 14, egid, 0, 0)
}

func ids32(secure, uid, euid, gid, egid uint32) []byte {
	return auxv32(6, 4096, 23, secure, 11, uid, 12, euid, 13, gid, 14, egid, 0, 0)
}

func TestUserMayRead(t *testing.T) {
	user := crashArgs{UID: 1000, GID: 100, Dumpable: 1}
	task := [][]byte{[]byte(plainStatus), []byte(plainStatus)}
	clean := procInfo{Status: []byte(plainStatus), Auxv: ids(0, 1000, 1000, 100, 100), ELFClass: 2,
		SameUserNS: true, TaskStatus: task, TasksOK: true}
	with := func(f func(p *procInfo)) procInfo {
		p := clean
		f(&p)
		return p
	}
	if !userMayRead(user, clean) {
		t.Fatal("an ordinary process should be readable by its user")
	}
	if !userMayRead(user, with(func(p *procInfo) { p.Auxv, p.ELFClass = ids32(0, 1000, 1000, 100, 100), 1 })) {
		t.Fatal("a 32-bit process's vector should parse")
	}
	deny := map[string]struct {
		a crashArgs
		p procInfo
	}{
		"root":                   {crashArgs{Dumpable: 1}, clean},
		"no %d":                  {crashArgs{UID: 1000, GID: 100, Dumpable: -1}, clean},
		"suidsafe":               {crashArgs{UID: 1000, GID: 100, Dumpable: 2}, clean},
		"not dumpable":           {crashArgs{UID: 1000, GID: 100, Dumpable: 0}, clean},
		"AT_SECURE":              {user, with(func(p *procInfo) { p.Auxv = ids(1, 1000, 1000, 100, 100) })},
		"no AT_SECURE":           {user, with(func(p *procInfo) { p.Auxv = auxv64(6, 4096, 11, 1000, 12, 1000, 13, 100, 14, 100, 0, 0) })},
		"no AT_UID":              {user, with(func(p *procInfo) { p.Auxv = auxv64(23, 0, 12, 1000, 13, 100, 14, 100, 0, 0) })},
		"no AT_NULL":             {user, with(func(p *procInfo) { p.Auxv = auxv64(23, 0, 11, 1000, 12, 1000, 13, 100, 14, 100) })},
		"AT_SECURE twice":        {user, with(func(p *procInfo) { p.Auxv = auxv64(23, 0, 23, 0, 11, 1000, 12, 1000, 13, 100, 14, 100, 0, 0) })},
		"unknown class":          {user, with(func(p *procInfo) { p.ELFClass = 0 })},
		"wrong class":            {user, with(func(p *procInfo) { p.ELFClass = 1 })},
		"no auxv":                {user, with(func(p *procInfo) { p.Auxv = nil })},
		"started as root":        {user, with(func(p *procInfo) { p.Auxv = ids(0, 0, 0, 0, 0) })},
		"started setuid":         {user, with(func(p *procInfo) { p.Auxv = ids(0, 1000, 0, 100, 100) })},
		"started other real uid": {user, with(func(p *procInfo) { p.Auxv = ids(0, 0, 1000, 100, 100) })},
		"started other real gid": {user, with(func(p *procInfo) { p.Auxv = ids(0, 1000, 1000, 7, 100) })},
		"started other gid":      {user, with(func(p *procInfo) { p.Auxv = ids(0, 1000, 1000, 100, 7) })},
		"euid differs": {user, with(func(p *procInfo) {
			p.Status = []byte(strings.Replace(plainStatus, "Uid:\t1000\t1000\t1000\t1000", "Uid:\t1000\t0\t0\t0", 1))
		})},
		"fsgid differs": {user, with(func(p *procInfo) {
			p.Status = []byte(strings.Replace(plainStatus, "Gid:\t100\t100\t100\t100", "Gid:\t100\t100\t100\t0", 1))
		})},
		"other user": {crashArgs{UID: 1001, GID: 100, Dumpable: 1}, clean},
		"no status":  {user, with(func(p *procInfo) { p.Status = nil })},
		"CapPrm": {user, with(func(p *procInfo) {
			p.Status = []byte(strings.Replace(plainStatus, "CapPrm:\t0000000000000000", "CapPrm:\t0000000000000400", 1))
		})},
		"CapEff": {user, with(func(p *procInfo) {
			p.Status = []byte(strings.Replace(plainStatus, "CapEff:\t0000000000000000", "CapEff:\t0000000000000001", 1))
		})},
		"no caps line":   {user, with(func(p *procInfo) { p.Status = []byte("Uid:\t1000\t1000\t1000\t1000\nGid:\t100\t100\t100\t100\n") })},
		"other userns":   {user, with(func(p *procInfo) { p.SameUserNS = false })},
		"threads unread": {user, with(func(p *procInfo) { p.TasksOK = false })},
		"thread euid": {user, with(func(p *procInfo) {
			p.TaskStatus = [][]byte{[]byte(plainStatus), []byte(strings.Replace(plainStatus, "Uid:\t1000\t1000\t1000\t1000", "Uid:\t1000\t0\t1000\t1000", 1))}
		})},
		"thread fsuid": {user, with(func(p *procInfo) {
			p.TaskStatus = [][]byte{[]byte(strings.Replace(plainStatus, "Uid:\t1000\t1000\t1000\t1000", "Uid:\t1000\t1000\t1000\t0", 1))}
		})},
		"thread caps": {user, with(func(p *procInfo) {
			p.TaskStatus = [][]byte{[]byte(strings.Replace(plainStatus, "CapEff:\t0000000000000000", "CapEff:\t0000000000000004", 1))}
		})},
		"system uid":    {crashArgs{UID: 999, GID: 100, Dumpable: 1}, clean},
		"dynamic uid":   {crashArgs{UID: 61184, GID: 100, Dumpable: 1}, clean},
		"nobody":        {crashArgs{UID: 65534, GID: 100, Dumpable: 1}, clean},
		"container uid": {crashArgs{UID: 524288, GID: 100, Dumpable: 1}, clean},
	}
	for name, c := range deny {
		if userMayRead(c.a, c.p) {
			t.Errorf("%s: user granted access", name)
		}
	}
}

func TestCgroupPath(t *testing.T) {
	if got := cgroupPath("0::/system/sshd\n"); got != "/system/sshd" {
		t.Errorf("v2: %q", got)
	}
	if got := cgroupPath("12:pids:/a\n0::/b\n"); got != "/b" {
		t.Errorf("hybrid: %q", got)
	}
	if got := cgroupPath("12:pids:/a\n"); got != "12:pids:/a" {
		t.Errorf("v1: %q", got)
	}
}

// Every class of UID that never gets a grant, at both ends, and the
// neighbours just outside, which do (they are ordinary users).
func TestUIDForSystemRanges(t *testing.T) {
	for _, r := range [][2]uint32{
		{0, 999}, {60578, 60705}, {61184, 65519}, {65534, 65535},
		{524288, 1879048191}, {2147352576, 2147418111}, {0xFFFFFFFF, 0xFFFFFFFF},
	} {
		for _, in := range []uint32{r[0], r[1]} {
			if !uidForSystem(in) {
				t.Errorf("uid %d is in %v and was not refused", in, r)
			}
		}
		for _, out := range []uint32{r[0] - 1, r[1] + 1} {
			if out == 999 || out == 1000 {
				continue
			}
			inOther := false
			for _, o := range [][2]uint32{{0, 999}, {60578, 60705}, {61184, 65519}, {65534, 65535}, {524288, 1879048191}, {2147352576, 2147418111}, {0xFFFFFFFF, 0xFFFFFFFF}} {
				if out >= o[0] && out <= o[1] {
					inOther = true
				}
			}
			if !inOther && uidForSystem(out) {
				t.Errorf("uid %d, next to %v, was refused", out, r)
			}
		}
	}
	if uidForSystem(1000) || uidForSystem(60577) || uidForSystem(60706) {
		t.Error("an ordinary uid was refused")
	}
}

// readTasks refuses what it cannot vouch for: no threads, too many, a
// name that is not a thread id, a status it may not read. A thread that
// is gone is left out, and the dump has to last until the list is read.
func TestReadTasks(t *testing.T) {
	// A name with a "-" has no status file, as a thread gone since the
	// directory was listed.
	mk := func(state string, names ...string) int {
		d := t.TempDir()
		os.MkdirAll(filepath.Join(d, "task"), 0o755)
		os.WriteFile(filepath.Join(d, "status"), []byte(state+plainStatus), 0o444)
		for _, n := range names {
			n, gone := strings.CutPrefix(n, "-")
			os.MkdirAll(filepath.Join(d, "task", n), 0o755)
			if !gone {
				os.WriteFile(filepath.Join(d, "task", n, "status"), []byte(plainStatus), 0o444)
			}
		}
		fd, err := unix.Open(d, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unix.Close(fd) })
		return fd
	}
	const dumping, over = "CoreDumping:\t1\n", "CoreDumping:\t0\n"
	for _, tc := range []struct {
		name  string
		state string
		tasks []string
		n     int
		ok    bool
	}{
		{"two threads", dumping, []string{"10", "11"}, 2, true},
		{"the dump over, no thread gone", over, []string{"10", "11"}, 0, false},
		{"dump state unknown, no thread gone", "", []string{"10", "11"}, 2, true},
		{"no threads", dumping, nil, 0, false},
		{"not a thread id", dumping, []string{"10", "x"}, 0, false},
		{"one gone", dumping, []string{"10", "-11", "12"}, 2, true},
		{"all gone", dumping, []string{"-10", "-11"}, 0, false},
		{"one gone, the dump over", over, []string{"10", "-11"}, 0, false},
		{"one gone, dump state unknown", "", []string{"10", "-11"}, 0, false},
	} {
		if l, ok := readTasks(mk(tc.state, tc.tasks...)); ok != tc.ok || len(l) != tc.n {
			t.Errorf("%s: %d, %v, want %d, %v", tc.name, len(l), ok, tc.n, tc.ok)
		}
	}
	many := func(n int) []string {
		var names []string
		for i := range n {
			names = append(names, strconv.Itoa(i+1))
		}
		return names
	}
	if l, ok := readTasks(mk(dumping, many(maxThreads)...)); !ok || len(l) != maxThreads {
		t.Errorf("%d threads: %d, %v", maxThreads, len(l), ok)
	}
	if _, ok := readTasks(mk(dumping, many(maxThreads+1)...)); ok {
		t.Error("more threads than are read were accepted")
	}
}

// readProc compares the user namespaces and reads the threads.
func TestReadProcNamespaceAndTasks(t *testing.T) {
	root := t.TempDir()
	old := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = old })
	pid := filepath.Join(root, "42")
	for _, d := range []string{"self/ns", "42/ns", "42/task/42", "42/task/43"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.WriteFile(filepath.Join(pid, "status"), []byte(plainStatus), 0o444)
	for _, n := range []string{"42", "43"} {
		os.WriteFile(filepath.Join(pid, "task", n, "status"), []byte("Name:\tt"+n+"\n"+plainStatus), 0o444)
	}
	os.Symlink("user:[1]", filepath.Join(root, "self/ns/user"))
	for link, want := range map[string]bool{"user:[1]": true, "user:[2]": false, "": false} {
		os.Remove(filepath.Join(pid, "ns/user"))
		if link != "" {
			os.Symlink(link, filepath.Join(pid, "ns/user"))
		}
		p, _, err := readProc(crashArgs{PID: 42, PidFD: -1})
		if err != nil {
			t.Fatal(err)
		}
		if p.SameUserNS != want {
			t.Errorf("namespace %q: same %v, want %v", link, p.SameUserNS, want)
		}
		if !p.TasksOK || len(p.TaskStatus) != 2 {
			t.Errorf("threads: %d, %v", len(p.TaskStatus), p.TasksOK)
		}
	}
}
