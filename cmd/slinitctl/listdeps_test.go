package main

import (
	"bytes"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

type fakeDepGraph struct {
	nodes map[uint32]depNode
	kids  map[uint32][]uint32
}

func (g fakeDepGraph) node(id uint32) depNode      { return g.nodes[id] }
func (g fakeDepGraph) children(id uint32) []uint32 { return g.kids[id] }

func TestRenderDepTree(t *testing.T) {
	prev := useColor
	useColor = false
	t.Cleanup(func() { useColor = prev })
	g := fakeDepGraph{
		nodes: map[uint32]depNode{
			1: {name: "boot"},
			2: {name: "network", mark: "●"},
			3: {name: "dhcpcd", mark: "×"},
			4: {name: "getty", mark: "○"},
			5: {name: "loop-a", mark: "●"},
		},
		kids: map[uint32][]uint32{
			1: {2, 4},
			2: {3, 5},
			5: {2}, // network -> loop-a -> network: a cycle
		},
	}
	var b bytes.Buffer
	renderDepTree(&b, g, 1, 0)
	want := `boot
● ├─network
× │ ├─dhcpcd
● │ └─loop-a
● │   └─network
○ └─getty
`
	if b.String() != want {
		t.Errorf("tree:\n%s\nwant:\n%s", b.String(), want)
	}

	b.Reset()
	renderDepTree(&b, g, 1, 1)
	if want := "boot\n● ├─network\n○ └─getty\n"; b.String() != want {
		t.Errorf("--depth 1:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestStateMark(t *testing.T) {
	cases := []struct {
		st     service.ServiceState
		failed bool
		mark   string
		colour string
	}{
		{service.StateStarted, false, "●", colorGreen},
		{service.StateStarting, false, "●", colorYellow},
		{service.StateStopped, false, "○", ""},
		{service.StateStopped, true, "×", colorRed},
	}
	for _, c := range cases {
		if m, col := stateMark(c.st, c.failed); m != c.mark || col != c.colour {
			t.Errorf("stateMark(%v, %v) = %q %q", c.st, c.failed, m, col)
		}
	}
	if requiresEdge(service.DepBefore) || requiresEdge(service.DepAfter) || !requiresEdge(service.DepWaitsFor) {
		t.Error("only requiring edges are followed")
	}
}

func TestParseListDepsArgs(t *testing.T) {
	name, rev, depth, err := parseListDepsArgs([]string{"--reverse", "foo", "--depth", "2"})
	if err != nil || name != "foo" || !rev || depth != 2 {
		t.Errorf("got %q %v %d %v", name, rev, depth, err)
	}
	if _, _, d, err := parseListDepsArgs([]string{"--level=3", "foo"}); err != nil || d != 3 {
		t.Errorf("--level=3: %d %v", d, err)
	}
	for _, bad := range [][]string{{}, {"a", "b"}, {"--depth"}, {"--depth=x", "a"}, {"--depth=-1", "a"}, {"--bogus", "a"}, {"--depth=2x", "a"}} {
		if _, _, _, err := parseListDepsArgs(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Against a daemon: the requiring edges are drawn, an after: edge is not,
// and --reverse draws the other way.
func TestListDependenciesDaemon(t *testing.T) {
	prev := useColor
	useColor = false
	t.Cleanup(func() { useColor = prev })
	set, conn := editTestDaemon(t)
	for _, n := range []string{"boot", "net", "dhcp", "late"} {
		addEditTestService(set, n, t.TempDir())
	}
	find := func(n string) service.Service { return set.FindService(n, false) }
	find("boot").Record().AddDep(find("net"), service.DepWaitsFor)
	find("net").Record().AddDep(find("dhcp"), service.DepRegular)
	find("boot").Record().AddDep(find("late"), service.DepAfter) // ordering only
	find("late").Record().AddDep(find("dhcp"), service.DepAfter) // ordering only
	find("net").Record().AddDep(find("dhcp"), service.DepAfter)  // a second edge net->dhcp

	var b bytes.Buffer
	if err := cmdListDependencies(&b, conn, []string{"boot"}); err != nil {
		t.Fatal(err)
	}
	if want := "boot\n○ └─net\n○   └─dhcp\n"; b.String() != want {
		t.Errorf("tree:\n%s\nwant:\n%s", b.String(), want)
	}
	b.Reset()
	if err := cmdListDependencies(&b, conn, []string{"--reverse", "dhcp"}); err != nil {
		t.Fatal(err)
	}
	if want := "dhcp\n○ └─net\n○   └─boot\n"; b.String() != want {
		t.Errorf("--reverse:\n%s\nwant:\n%s", b.String(), want)
	}
}
