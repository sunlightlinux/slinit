package main

import (
	"encoding/binary"
	"net"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func treeEntries(names ...string) []control.SvcInfoEntry {
	var out []control.SvcInfoEntry
	for _, n := range names {
		out = append(out, control.SvcInfoEntry{Name: n, State: service.StateStarted, TargetState: service.StateStarted})
	}
	return out
}

func renderTree(t *testing.T, names []string, deps map[string][]string, patterns ...string) string {
	t.Helper()
	var b strings.Builder
	renderListTree(&b, treeEntries(names...), func(n string) []string { return deps[n] }, patterns)
	// The state column is list's own and is the same on every line here.
	var lines []string
	if b.Len() == 0 {
		return ""
	}
	for _, l := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
		_, rest, ok := strings.Cut(l, "] ")
		if !ok {
			t.Fatalf("line without list's state column: %q", l)
		}
		lines = append(lines, rest)
	}
	return strings.Join(lines, "\n")
}

func TestListTreeDrawsEachServiceBelowWhatNeedsIt(t *testing.T) {
	got := renderTree(t, []string{"boot", "dbus", "getty", "misc", "network"}, map[string][]string{
		"boot":    {"network", "getty"}, // drawn by name, not in the order given
		"getty":   {"misc"},
		"network": {"misc", "dbus", "dbus"}, // a dependency named twice is one branch
	})
	want := strings.Join([]string{
		"boot",
		"├─getty",
		"│ └─misc",
		"└─network",
		"  ├─dbus",
		"  └─misc",
	}, "\n")
	if got != want {
		t.Errorf("tree:\n%s\nwant:\n%s", got, want)
	}
}

// A service many depend on is drawn in full once; after that its name and
// a mark, when there was something below it.
func TestListTreeDrawsASharedSubtreeOnce(t *testing.T) {
	got := renderTree(t, []string{"a", "b", "leaf", "shared"}, map[string][]string{
		"a":      {"shared"},
		"b":      {"shared", "leaf"},
		"shared": {"leaf"},
	})
	want := strings.Join([]string{
		"a",
		"└─shared",
		"  └─leaf",
		"b",
		"├─leaf",
		"└─shared (*)",
	}, "\n")
	if got != want {
		t.Errorf("tree:\n%s\nwant:\n%s", got, want)
	}
}

// Services that only depend on each other have no root: the tree starts at
// the first of them by name, and ends where it comes round.
func TestListTreeEndsACycle(t *testing.T) {
	got := renderTree(t, []string{"alone", "x", "y", "z"}, map[string][]string{
		"x": {"y"}, "y": {"z"}, "z": {"x"},
	})
	want := strings.Join([]string{
		"alone",
		"x",
		"└─y",
		"  └─z",
		"    └─x (*)",
	}, "\n")
	if got != want {
		t.Errorf("tree:\n%s\nwant:\n%s", got, want)
	}
}

func TestListTreeStartsAtThePatterns(t *testing.T) {
	deps := map[string][]string{"boot": {"web1", "web2"}, "web1": {"db"}, "web2": {"db"}, "db": {"misc"}}
	got := renderTree(t, []string{"boot", "db", "misc", "web1", "web2"}, deps, "web*")
	want := strings.Join([]string{
		"web1",
		"└─db",
		"  └─misc",
		"web2",
		"└─db (*)",
	}, "\n")
	if got != want {
		t.Errorf("tree:\n%s\nwant:\n%s", got, want)
	}
	if got := renderTree(t, []string{"boot", "db"}, deps, "nothing*"); got != "" {
		t.Errorf("a pattern that matches nothing drew %q", got)
	}
}

// A dependency that is not in the list (unloaded since, or a placeholder)
// is not drawn.
func TestListTreeLeavesOutWhatIsNotListed(t *testing.T) {
	got := renderTree(t, []string{"a"}, map[string][]string{"a": {"gone", "a"}})
	if got != "a" {
		t.Errorf("tree = %q, want only a", got)
	}
}

// The line of a service in the tree is its line in list, the branch
// before its name.
func TestListTreeKeepsListsLine(t *testing.T) {
	e := control.SvcInfoEntry{Name: "sshd", State: service.StateStarted, TargetState: service.StateStarted, PID: 42}
	if got, want := listLine(e, "│ └─"), "[{+}     ] │ └─sshd (pid: 42)"; got != want {
		t.Errorf("listLine = %q, want %q", got, want)
	}
}

func svcInfoPayload(name string) []byte {
	buf := make([]byte, 2+len(name)+8)
	binary.LittleEndian.PutUint16(buf, uint16(len(name)))
	copy(buf[2:], name)
	off := 2 + len(name)
	buf[off], buf[off+1] = uint8(service.StateStarted), uint8(service.StateStarted)
	return buf
}

// listDaemon answers list, find and the dependencies query for services
// given in the daemon's order, which is not by name.
func listDaemon(t *testing.T, order []string, deps map[string][]string) net.Conn {
	t.Helper()
	handle := map[string]uint32{}
	name := map[uint32]string{}
	for i, n := range order {
		handle[n], name[uint32(i+10)] = uint32(i+10), n
	}
	return scripted(t, func(d net.Conn) {
		for {
			cmd, payload, err := control.ReadPacket(d)
			if err != nil {
				return
			}
			switch cmd {
			case control.CmdListServices:
				for _, n := range order {
					_ = control.WritePacket(d, control.RplySvcInfo, svcInfoPayload(n))
				}
				_ = control.WritePacket(d, control.RplyListDone, nil)
			case control.CmdFindService:
				n, _, _ := control.DecodeServiceName(payload)
				h, ok := handle[n]
				if !ok {
					_ = control.WritePacket(d, control.RplyNoService, nil)
					continue
				}
				rec := make([]byte, 6)
				binary.LittleEndian.PutUint32(rec[1:5], h)
				_ = control.WritePacket(d, control.RplyServiceRecord, rec)
			case control.CmdQueryDependencies:
				ds := deps[name[binary.LittleEndian.Uint32(payload)]]
				out := make([]byte, 4, 4+5*len(ds))
				binary.LittleEndian.PutUint32(out, uint32(len(ds)))
				for _, dn := range ds {
					dt := service.DepRegular
					if strings.HasPrefix(dn, "after:") {
						dn, dt = strings.TrimPrefix(dn, "after:"), service.DepAfter
					}
					out = binary.LittleEndian.AppendUint32(out, handle[dn])
					out = append(out, byte(dt))
				}
				_ = control.WritePacket(d, control.RplyDependencies, out)
			default:
				_ = control.WritePacket(d, control.RplyBadReq, nil)
			}
		}
	})
}

// The daemon lists in no order; list prints by name, a capital letter
// where its small one would be.
func TestListIsByName(t *testing.T) {
	conn := listDaemon(t, []string{"sshd", "boot", "dbus", "Xorg", "acpid"}, nil)
	entries, err := listServiceEntries(conn)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name)
	}
	if want := "acpid boot dbus sshd Xorg"; strings.Join(got, " ") != want {
		t.Errorf("list order = %v, want %s", got, want)
	}
}

// list --tree over the protocol: dependencies come by handle, and an edge
// that only orders two starts is no branch.
func TestCmdListTree(t *testing.T) {
	conn := listDaemon(t, []string{"sshd", "boot", "misc", "dbus"}, map[string][]string{
		"boot": {"sshd", "dbus"},
		"sshd": {"misc", "after:dbus"},
	})
	var b strings.Builder
	if err := cmdListTree(&b, conn, nil); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"[{+}     ] boot",
		"[{+}     ] ├─dbus",
		"[{+}     ] └─sshd",
		"[{+}     ]   └─misc",
		"",
	}, "\n")
	if b.String() != want {
		t.Errorf("list --tree:\n%s\nwant:\n%s", b.String(), want)
	}
}

// --tree draws list's lines; the forms that print something else, or
// only some services, are refused with it.
func TestListTreeRefusesOtherForms(t *testing.T) {
	sock := t.TempDir() + "/none"
	for _, args := range [][]string{
		{"list", "--tree", "--failed"}, {"ls", "--tree", "-j"}, {"list", "--tree", "--state=active"},
		{"list", "--tree", "-t", "socket"},
	} {
		rc, _, errs := runMain(t, nil, sock, args...)
		if rc != 2 || !strings.Contains(errs, "--tree takes patterns only") {
			t.Errorf("%v: rc=%d, stderr %q; want a usage error", args, rc, errs)
		}
	}
}
