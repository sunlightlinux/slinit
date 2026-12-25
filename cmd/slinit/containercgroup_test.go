package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Where a system instance makes its slices: a machine's PID 1 at the root,
// a container's below the cgroup it was given, after leaving it for
// init.scope; never at the root of a host's hierarchy it only sees.
func TestSystemCgroup(t *testing.T) {
	const pod = "/kubepods.slice/pod1/c1"
	self := strconv.Itoa(os.Getpid())
	for name, c := range map[string]struct {
		pid1       bool
		own, first string // /proc/self/cgroup, /proc/1/cgroup
		at         string // the cgroup that has the files below
		typ        string // its cgroup.type; "": the root cgroup, without one
		procs      string
		scope      string // the processes of its init.scope, which is there then
		refuse     error  // to a process entering init.scope
		root, top  string
		moved      []string // into init.scope
		told       bool
		sub        string // cgroup.subtree_control before
		populated  bool   // processes in the slice below
		left       int
		wrote      string // to cgroup.subtree_control
	}{
		"machine":              {pid1: true, own: "/", at: "/", root: "/", top: "/"},
		"machine, init.scope":  {pid1: true, own: "/init.scope", at: "/", root: "/", top: "/"},
		"cgroup namespace":     {pid1: true, own: "/", at: "/", typ: "domain", procs: self, root: "/", top: "/", moved: []string{self}},
		"others there":         {pid1: true, own: "/", at: "/", typ: "domain", procs: "0\n7\n" + self + "\n9", root: "/", top: "/", moved: []string{self, "7", "9"}, left: 1},
		"soft-reboot":          {pid1: true, own: "/init.scope", at: "/", typ: "domain", scope: self, root: "/", top: "/", moved: []string{self}},
		"no cgroup namespace":  {pid1: true, own: pod, at: pod, typ: "domain", procs: self, root: pod, top: pod, moved: []string{self}},
		"same, soft-reboot":    {pid1: true, own: pod + "/init.scope", at: pod, typ: "domain", scope: self, root: pod, top: pod, moved: []string{self}},
		"read-only":            {pid1: true, own: pod, at: pod, typ: "domain", procs: self, refuse: syscall.EROFS, root: "/", top: "/", told: true},
		"not writable":         {pid1: true, own: "/", at: "/", typ: "domain", procs: self, refuse: syscall.EACCES, root: "/", top: "/", told: true},
		"refused":              {pid1: true, own: "/", at: "/", typ: "domain", procs: self, refuse: syscall.EOPNOTSUPP, told: true},
		"threaded":             {pid1: true, own: "/", at: "/", typ: "threaded", told: true},
		"below a threaded one": {pid1: true, own: "/", at: "/", typ: "domain invalid", told: true},
		"outside namespace":    {pid1: true, own: "/../x", at: "/", typ: "domain", told: true},
		"own one not mounted":  {pid1: true, own: "/elsewhere", at: "/", told: true},
		"left handing down": {pid1: true, own: "/", at: "/", typ: "domain threaded", sub: "cpu pids", procs: self, root: "/", top: "/",
			moved: []string{self}, wrote: "-cpu -pids +memory +pids"},
		"handing down, in use": {pid1: true, own: "/", at: "/", typ: "domain threaded", sub: "pids", populated: true, procs: self, told: true},
		"handing down, read-only": {pid1: true, own: "/", at: "/", typ: "domain threaded", sub: "pids", procs: self, refuse: syscall.EROFS,
			root: "/", top: "/", told: true, wrote: "-pids"},
		"mount of another":      {pid1: true, own: "/", at: "/", typ: "domain", procs: "7", told: true},
		"docker run --init":     {own: "/", first: "/", at: "/", typ: "domain", procs: "1\n" + self, root: "/", top: "/", moved: []string{self, "1"}},
		"under a manager":       {own: pod, first: "/init.scope", at: pod, typ: "domain", procs: self, root: "/"},
		"unshare -C in a login": {own: "/", first: "/../../../init.scope", at: "/", typ: "domain", procs: self, root: "/"},
	} {
		t.Run(name, func(t *testing.T) {
			proc, mount := t.TempDir(), t.TempDir()
			write := func(p, s string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.first == "" {
				c.first = c.own
			}
			write(proc+"/self/cgroup", "1:name=x:/legacy\n0::"+c.own+"\n")
			write(proc+"/1/cgroup", "0::"+c.first+"\n")
			write(mount+"/cgroup.controllers", "cpu memory pids\n")
			dir := filepath.Join(mount, c.at)
			write(dir+"/cgroup.procs", c.procs+"\n")
			if c.scope != "" {
				write(dir+"/init.scope/cgroup.procs", c.scope+"\n")
			}
			if c.typ != "" {
				write(dir+"/cgroup.type", c.typ+"\n")
			}
			write(dir+"/cgroup.controllers", "cpu memory pids\n")
			write(dir+"/cgroup.subtree_control", c.sub+"\n")
			write(dir+"/a.slice/cgroup.events", map[bool]string{false: "populated 0\n", true: "populated 1\n"}[c.populated])
			var moved, wrote []string
			old := moveToCgroup
			moveToCgroup = func(to, pid string) error {
				if to != filepath.Join(dir, "init.scope") {
					t.Errorf("process %s moved to %s", pid, to)
				}
				if c.refuse != nil {
					return c.refuse
				}
				moved = append(moved, pid)
				b, _ := os.ReadFile(dir + "/cgroup.procs")
				left := slices.DeleteFunc(strings.Fields(string(b)), func(p string) bool { return p == pid })
				write(dir+"/cgroup.procs", strings.Join(left, "\n"))
				return nil
			}
			oldWrite := writeCgroup
			writeCgroup = func(file, s string) error {
				if file != dir+"/cgroup.subtree_control" {
					t.Errorf("%q written to %s", s, file)
				}
				wrote = append(wrote, s)
				return c.refuse
			}
			defer func() { moveToCgroup, writeCgroup = old, oldWrite }()

			got := systemCgroup(proc, mount, c.pid1)
			at := func(p string) string {
				if p == "" {
					return ""
				}
				return filepath.Join(mount, p)
			}
			if got.root != at(c.root) || got.top != at(c.top) || (got.err != nil) != c.told {
				t.Errorf("slices under %q, top %q, %v; want %q, %q, told: %v", got.root, got.top, got.err, at(c.root), at(c.top), c.told)
			}
			if c.wrote == "" && got.vacate != nil {
				c.wrote = "+memory +pids"
			}
			if w := strings.Join(wrote, " "); w != c.wrote || got.left != c.left || got.refused != nil {
				t.Errorf("handed down %q, want %q; %d left, want %d; refused %v", w, c.wrote, got.left, c.left, got.refused)
			}
			if !slices.Equal(moved, c.moved) {
				t.Errorf("moved %v, want %v", moved, c.moved)
			}
			if _, err := os.Stat(dir + "/init.scope"); (err == nil) != (len(c.moved) > 0 || c.scope != "") {
				t.Errorf("init.scope: %v", err)
			}
		})
	}
}

// Mounted only by a service: asked again until it is there.
func TestSystemCgroupNotMountedYet(t *testing.T) {
	proc, mount := t.TempDir(), t.TempDir()
	check := func(what string, late bool) {
		t.Helper()
		if got := systemCgroup(proc, mount, true); got.root != mount || got.top != mount || got.late != late || got.err != nil {
			t.Errorf("%s: %+v", what, got)
		}
	}
	check("no /proc", true)
	if err := os.Mkdir(proc+"/self", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(proc+"/self/cgroup", []byte("0::/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check("no cgroup file system", true)
	for _, f := range []string{"cgroup.controllers", "cgroup.procs"} {
		if err := os.WriteFile(filepath.Join(mount, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check("mounted", false)
}

// What came into the cgroup since is moved out when a controller is refused.
func TestHandControllersDownVacates(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/cgroup.controllers", []byte("cpu pids memory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := writeCgroup
	defer func() { writeCgroup = old }()
	busy := true
	writeCgroup = func(_, s string) error {
		if busy {
			return syscall.EBUSY
		}
		return nil
	}
	if err := handControllersDown(dir, func() bool { busy = false; return true }); err != nil {
		t.Error(err)
	}
	busy = true
	if err := handControllersDown(dir, func() bool { return false }); err == nil || strings.Contains(err.Error(), "cpu") ||
		!strings.Contains(err.Error(), "memory") {
		t.Errorf("nothing to move: %v", err)
	}
}
