package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sort"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// list --tree: the loaded services as trees, each service with the ones
// it depends on below it, in list's own lines:
//
//	[[+]     ] boot
//	[{+}     ] ├─getty (pid: 412)
//	[{+}     ] │ └─misc
//	[{+}     ] └─network
//	[{+}     ]   └─misc (*)
//
// The trees start at the services that no other loaded service depends
// on, or at the ones the patterns name. The edges are list-dependencies'
// (before and after order two starts and are left out), and names are in
// alphabetical order at every level. A service is drawn in full once: where
// it comes again, "(*)" after it says that what it depends on is drawn
// above, which also ends a cycle.

// renderListTree draws entries, which are sorted by name. deps gives the
// names a service depends on; one that is not in entries is not drawn.
func renderListTree(w io.Writer, entries []control.SvcInfoEntry, deps func(name string) []string, patterns []string) {
	byName := make(map[string]control.SvcInfoEntry, len(entries))
	for _, e := range entries {
		byName[e.Name] = e
	}
	kids := make(map[string][]string, len(entries))
	isKid := map[string]bool{}
	for _, e := range entries {
		seen := map[string]bool{}
		var k []string
		for _, d := range deps(e.Name) {
			if _, loaded := byName[d]; loaded && !seen[d] && d != e.Name {
				seen[d] = true
				k = append(k, d)
				isKid[d] = true
			}
		}
		sort.Slice(k, func(i, j int) bool { return nameLess(k[i], k[j]) })
		kids[e.Name] = k
	}

	drawn := map[string]bool{}
	var walk func(name, prefix string)
	walk = func(name, prefix string) {
		drawn[name] = true
		k := kids[name]
		for i, c := range k {
			branch, more := "├─", "│ "
			if i == len(k)-1 {
				branch, more = "└─", "  "
			}
			again := drawn[c]
			fmt.Fprintln(w, listLine(byName[c], prefix+branch)+againMark(again, kids[c]))
			if !again {
				walk(c, prefix+more)
			}
		}
	}
	root := func(name string) {
		again := drawn[name]
		fmt.Fprintln(w, listLine(byName[name], "")+againMark(again, kids[name]))
		if !again {
			walk(name, "")
		}
	}

	if len(patterns) > 0 {
		for _, e := range entries {
			if matchesPatterns(patterns, e.Name) {
				root(e.Name)
			}
		}
		return
	}
	for _, e := range entries {
		if !isKid[e.Name] {
			root(e.Name)
		}
	}
	// What is left hangs on a cycle that nothing outside it depends on:
	// start at its first name.
	for _, e := range entries {
		if !drawn[e.Name] {
			root(e.Name)
		}
	}
}

// againMark marks a service that is drawn in full further up, when there
// was something below it to leave out.
func againMark(again bool, kids []string) string {
	if again && len(kids) > 0 {
		return " (*)"
	}
	return ""
}

// findLoadedHandle is the handle of a loaded service. It finds the service
// rather than loads it: a listing must not load from disk one that another
// client unloaded since.
func findLoadedHandle(conn net.Conn, name string) (uint32, bool, error) {
	if err := control.WritePacket(conn, control.CmdFindService, control.EncodeServiceName(name)); err != nil {
		return 0, false, err
	}
	rply, payload, err := readReply(conn)
	if err != nil {
		return 0, false, err
	}
	if rply == control.RplyNoService {
		return 0, false, nil
	}
	if rply != control.RplyServiceRecord || len(payload) < 5 {
		return 0, false, fmt.Errorf("find %s: unexpected reply %s", name, control.ReplyWord(rply))
	}
	return binary.LittleEndian.Uint32(payload[1:5]), true, nil
}

func cmdListTree(w io.Writer, conn net.Conn, patterns []string) error {
	entries, err := listServiceEntries(conn)
	if err != nil {
		return err
	}
	handles := make(map[string]uint32, len(entries))
	names := make(map[uint32]string, len(entries))
	for _, e := range entries {
		h, loaded, err := findLoadedHandle(conn, e.Name)
		if err != nil {
			return err
		}
		if loaded {
			handles[e.Name], names[h] = h, e.Name
		}
	}
	deps := make(map[string][]string, len(entries))
	for _, e := range entries {
		h, loaded := handles[e.Name]
		if !loaded {
			continue
		}
		reqs, err := queryRequirements(conn, h)
		if err != nil {
			return err
		}
		for _, r := range reqs {
			if n, ok := names[r]; ok {
				deps[e.Name] = append(deps[e.Name], n)
			}
		}
	}
	renderListTree(w, entries, func(name string) []string { return deps[name] }, patterns)
	return nil
}
