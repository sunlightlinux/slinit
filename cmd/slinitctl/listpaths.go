package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// pathRow is one watch of list-paths: a start-on-path-* path, what
// about it starts the service, and the service.
type pathRow struct {
	path, condition, name, state string
}

// pathShowKeys are the show keys a service's start-on-path-* stanzas
// appear under, a key per kind, and the systemd .path condition each one
// is (list-paths prints the condition as systemctl does).
var pathShowKeys = []struct{ key, condition string }{
	{"StartOnPathExists", "PathExists"},
	{"StartOnPathExistsGlob", "PathExistsGlob"},
	{"StartOnPathChanged", "PathChanged"},
	{"StartOnPathModified", "PathModified"},
	{"StartOnDirectoryNotEmpty", "DirectoryNotEmpty"},
}

// cmdListPaths lists the start-on-path-* watches of the loaded services:
// systemctl list-paths, where the .path unit and the service it starts
// are one slinit service. Like list-sockets it reads them from show,
// and with patterns lists only the services whose name matches one.
func cmdListPaths(conn net.Conn, patterns []string) error {
	conn = bufferedConn{conn, bufio.NewReaderSize(conn, 64<<10)}
	entries, err := listServiceEntries(conn)
	if err != nil {
		return err
	}
	var rows []pathRow
	for _, e := range entries {
		if !matchesPatterns(patterns, e.Name) {
			continue
		}
		body, err := showBody(conn, e.Name)
		if errors.Is(err, errNotLoaded) {
			continue // unloaded meanwhile
		}
		if err != nil {
			return err
		}
		rows = append(rows, pathRowsFrom(e.Name, e.State, body)...)
	}
	if len(rows) == 0 && len(patterns) > 0 {
		fmt.Fprintf(&stdout, "No loaded service matching %s watches a path.\n", strings.Join(patterns, " "))
		return nil
	}
	printPaths(&stdout, rows)
	return nil
}

// nameLess orders service names as a reader looks for them: letters
// without their case (NetworkManager between misc and polkitd), and two
// names that differ only by case in a fixed order.
func nameLess(a, b string) bool {
	if la, lb := strings.ToLower(a), strings.ToLower(b); la != lb {
		return la < lb
	}
	return a < b
}

// listServiceEntries reads a CmdListServices reply: the loaded services,
// by name.
func listServiceEntries(conn net.Conn) ([]control.SvcInfoEntry, error) {
	if err := control.WritePacket(conn, control.CmdListServices, nil); err != nil {
		return nil, err
	}
	var entries []control.SvcInfoEntry
	for {
		rply, payload, err := readReply(conn)
		if err != nil {
			return nil, err
		}
		if rply == control.RplyListDone {
			// By name: the daemon lists in no order, and not in the
			// same one twice.
			sort.SliceStable(entries, func(i, j int) bool { return nameLess(entries[i].Name, entries[j].Name) })
			return entries, nil
		}
		if rply != control.RplySvcInfo {
			return nil, fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
		}
		entry, _, err := control.DecodeSvcInfo(payload)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
}

// pathRowsFrom reads a show body's per-kind start-on-path keys.
func pathRowsFrom(name string, state service.ServiceState, body string) []pathRow {
	vals := map[string]string{}
	for _, line := range strings.Split(body, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			vals[k] = v
		}
	}
	var rows []pathRow
	for _, k := range pathShowKeys {
		for _, p := range splitAbsPaths(vals[k.key]) {
			rows = append(rows, pathRow{path: p, condition: k.condition, name: name, state: strings.ToLower(state.String())})
		}
	}
	return rows
}

func printPaths(w io.Writer, rows []pathRow) {
	if len(rows) == 0 {
		fmt.Fprintln(w, "No loaded service watches a path (start-on-path-*).")
		return
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].path < rows[j].path })
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PATH\tCONDITION\tSERVICE\tSTATE")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.path, r.condition, r.name, r.state)
	}
	tw.Flush()
	fmt.Fprintf(w, "\n%d path(s) listed.\n", len(rows))
}

// splitAbsPaths splits show's space-joined list of absolute paths. A
// start-on-path-* path may hold a space, so the split is at a space
// followed by "/", where the next absolute path begins; only a path with
// " /" inside it is split wrongly.
func splitAbsPaths(v string) []string {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	var out []string
	for {
		i := strings.Index(v, " /")
		if i < 0 {
			return append(out, v)
		}
		out = append(out, v[:i])
		v = v[i+1:]
	}
}
