package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// list-dependencies, systemctl's tree of what a service needs (or, with
// --reverse, of what needs it):
//
//	boot
//	● ├─network
//	● │ └─dhcpcd
//	○ └─getty
//
// The mark is the state, as systemctl draws it: ● started (green; yellow
// while starting or stopping), ○ stopped, × failed (red). Only edges that
// require something are followed (regular, wants, waits-for, milestone,
// prepared-by); before/after order two starts and require nothing, as
// systemctl leaves After= out unless asked. A service already on the path
// is drawn but not expanded again, so a cycle ends.

// depNode is one service in the tree.
type depNode struct {
	name   string
	mark   string // ●, ○ or ×
	colour string
}

// depGraph is what the renderer needs: a node's children. Kept apart from
// the control connection so the drawing is tested on its own.
type depGraph interface {
	node(id uint32) depNode
	children(id uint32) []uint32
}

// renderDepTree writes the tree below root, depth-first, children in the
// order the graph gives them. maxDepth 0 is unlimited.
func renderDepTree(w io.Writer, g depGraph, root uint32, maxDepth int) {
	fmt.Fprintln(w, g.node(root).name)
	onPath := map[uint32]bool{root: true}
	var walk func(id uint32, prefix string, depth int)
	walk = func(id uint32, prefix string, depth int) {
		kids := g.children(id)
		for i, k := range kids {
			last := i == len(kids)-1
			branch, more := "├─", "│ "
			if last {
				branch, more = "└─", "  "
			}
			n := g.node(k)
			fmt.Fprintf(w, "%s %s%s%s\n", paint(n.colour, n.mark), prefix, branch, n.name)
			if onPath[k] || (maxDepth > 0 && depth+1 >= maxDepth) {
				continue
			}
			onPath[k] = true
			walk(k, prefix+more, depth+1)
			delete(onPath, k)
		}
	}
	walk(root, "", 0)
}

// requiresEdge: the dependency types list-dependencies follows.
func requiresEdge(dt service.DependencyType) bool {
	return dt != service.DepBefore && dt != service.DepAfter
}

// connDepGraph is depGraph over the control connection, by handle, so
// walking the tree loads nothing more (the root is loaded, as status
// loads it).
type connDepGraph struct {
	conn    net.Conn
	reverse bool
	nodes   map[uint32]depNode
	kids    map[uint32][]uint32
	err     error // the first protocol failure, reported once the tree is drawn
}

func (g *connDepGraph) node(h uint32) depNode {
	if n, ok := g.nodes[h]; ok {
		return n
	}
	n := depNode{name: fmt.Sprintf("handle %d", h), mark: "?"}
	if name, err := handleName(g.conn, h); err == nil {
		n.name = name
	} else if g.err == nil {
		g.err = err
	}
	if err := control.WritePacket(g.conn, control.CmdServiceStatus5, control.EncodeHandle(h)); err == nil {
		if rply, payload, err := readReply(g.conn); err == nil && rply == control.RplyServiceStatus {
			if st, err := control.DecodeServiceStatus5(payload); err == nil {
				n.mark, n.colour = stateMark(st.State, control.StatusShowsFailure(st))
			}
		}
	}
	g.nodes[h] = n
	return n
}

// stateMark is systemctl's glyph and colour for a state.
func stateMark(st service.ServiceState, failed bool) (string, string) {
	switch {
	case failed:
		return "×", colorRed
	case st == service.StateStarted:
		return "●", colorGreen
	case st == service.StateStarting || st == service.StateStopping:
		return "●", colorYellow
	}
	return "○", ""
}

func (g *connDepGraph) children(h uint32) []uint32 {
	if k, ok := g.kids[h]; ok {
		return k
	}
	var kids []uint32
	var err error
	if g.reverse {
		kids, err = queryDependents(g.conn, h)
	} else {
		kids, err = queryRequirements(g.conn, h)
	}
	if err != nil && g.err == nil {
		g.err = err
	}
	g.kids[h] = kids
	return kids
}

// queryRequirements is a service's dependencies that require something,
// once each.
func queryRequirements(conn net.Conn, h uint32) ([]uint32, error) {
	return queryDependencies(conn, h, requiresEdge)
}

// queryDependencies is a service's dependencies of the types that keep
// takes, once each.
func queryDependencies(conn net.Conn, h uint32, keep func(service.DependencyType) bool) ([]uint32, error) {
	if err := control.WritePacket(conn, control.CmdQueryDependencies, control.EncodeHandle(h)); err != nil {
		return nil, err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return nil, err
	}
	if rply != control.RplyDependencies || len(payload) < 4 {
		return nil, fmt.Errorf("dependencies query failed: reply %s", control.ReplyWord(rply))
	}
	count := int(binary.LittleEndian.Uint32(payload))
	seen := map[uint32]bool{}
	var out []uint32
	for i, off := 0, 4; i < count && off+5 <= len(payload); i, off = i+1, off+5 {
		dh := binary.LittleEndian.Uint32(payload[off:])
		if keep(service.DependencyType(payload[off+4])) && !seen[dh] {
			seen[dh] = true
			out = append(out, dh)
		}
	}
	return out, nil
}

// queryDependents is the services that require h, once each.
func queryDependents(conn net.Conn, h uint32) ([]uint32, error) {
	return queryDependentsBy(conn, h, requiresEdge)
}

// queryDependentsBy is the services with an edge to h that keep wants,
// once each. The daemon's dependents list carries no edge types and holds
// the ordering-only before/after edges too, so each one's own dependencies
// are asked for h, as the forward tree follows.
func queryDependentsBy(conn net.Conn, h uint32, keep func(service.DependencyType) bool) ([]uint32, error) {
	all, err := queryAllDependents(conn, h)
	if err != nil {
		return nil, err
	}
	seen := map[uint32]bool{}
	var out []uint32
	for _, d := range all {
		if seen[d] {
			continue
		}
		seen[d] = true
		reqs, err := queryDependencies(conn, d, keep)
		if err != nil {
			return out, err
		}
		for _, r := range reqs {
			if r == h {
				out = append(out, d)
				break
			}
		}
	}
	return out, nil
}

// queryAllDependents is the daemon's dependents list for h, edges of
// every kind, repeats included.
func queryAllDependents(conn net.Conn, h uint32) ([]uint32, error) {
	if err := control.WritePacket(conn, control.CmdQueryDependents, control.EncodeHandle(h)); err != nil {
		return nil, err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return nil, err
	}
	if rply != control.RplyDependents || len(payload) < 4 {
		return nil, fmt.Errorf("dependents query failed: reply %s", control.ReplyWord(rply))
	}
	count := int(binary.LittleEndian.Uint32(payload))
	var out []uint32
	for i, off := 0, 4; i < count && off+4 <= len(payload); i, off = i+1, off+4 {
		out = append(out, binary.LittleEndian.Uint32(payload[off:]))
	}
	return out, nil
}

func handleName(conn net.Conn, h uint32) (string, error) {
	if err := control.WritePacket(conn, control.CmdQueryServiceName, control.EncodeHandle(h)); err != nil {
		return "", err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return "", err
	}
	if rply != control.RplyServiceName {
		return "", fmt.Errorf("name query failed: reply %s", control.ReplyWord(rply))
	}
	name, _, err := control.DecodeServiceName(payload)
	return name, err
}

// parseListDepsArgs: SERVICE [--reverse] [--depth N] (systemctl's
// --level is taken for --depth), options anywhere.
func parseListDepsArgs(args []string) (name string, reverse bool, depth int, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--reverse" || a == "-r":
			reverse = true
		case a == "--depth" || a == "--level":
			if i+1 >= len(args) {
				return "", false, 0, usagef("%s needs a number", a)
			}
			i++
			a = "--depth=" + args[i]
			fallthrough
		case strings.HasPrefix(a, "--depth=") || strings.HasPrefix(a, "--level="):
			v := a[strings.IndexByte(a, '=')+1:]
			if _, e := fmt.Sscanf(v, "%d", &depth); e != nil || depth < 0 || fmt.Sprint(depth) != v {
				return "", false, 0, usagef("bad depth %q", v)
			}
		case strings.HasPrefix(a, "-"):
			return "", false, 0, usagef("unknown option %s", a)
		case name != "":
			return "", false, 0, usagef("one service at a time")
		default:
			name = a
		}
	}
	if name == "" {
		return "", false, 0, usagef("usage: slinitctl list-dependencies [--reverse] [--depth N] SERVICE")
	}
	return name, reverse, depth, nil
}

func cmdListDependencies(w io.Writer, conn net.Conn, args []string) error {
	name, reverse, depth, err := parseListDepsArgs(args)
	if err != nil {
		return err
	}
	root, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}
	g := &connDepGraph{conn: conn, reverse: reverse, nodes: map[uint32]depNode{}, kids: map[uint32][]uint32{}}
	g.nodes[root] = depNode{name: name}
	renderDepTree(w, g, root, depth)
	return g.err
}
