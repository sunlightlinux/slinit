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

// socketRow is one listener of list-sockets: what a socket-listen names,
// and the service it is passed to.
type socketRow struct {
	listen, kind, name, state string
}

// cmdListSockets lists the socket-listen listeners of the loaded
// services: systemctl list-sockets, where the socket unit and the service
// it activates are one slinit service. It reads them from show, so it
// needs nothing the daemon does not already answer. With patterns, only
// the services whose name matches one (since 4.15.0).
func cmdListSockets(conn net.Conn, patterns []string) error {
	conn = bufferedConn{conn, bufio.NewReaderSize(conn, 64<<10)}
	if err := control.WritePacket(conn, control.CmdListServices, nil); err != nil {
		return err
	}
	var entries []control.SvcInfoEntry
	for {
		rply, payload, err := readReply(conn)
		if err != nil {
			return err
		}
		if rply == control.RplyListDone {
			break
		}
		if rply != control.RplySvcInfo {
			return fmt.Errorf("unexpected reply: %s", control.ReplyWord(rply))
		}
		entry, _, err := control.DecodeSvcInfo(payload)
		if err != nil {
			return err
		}
		entries = append(entries, entry)
	}
	var rows []socketRow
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
		rows = append(rows, socketRowsFrom(e.Name, e.State, body)...)
	}
	if len(rows) == 0 && len(patterns) > 0 {
		fmt.Fprintf(&stdout, "No loaded service matching %s has a socket-listen.\n", strings.Join(patterns, " "))
		return nil
	}
	printSockets(&stdout, rows)
	return nil
}

// socketRowsFrom reads a show body. SocketPaths lists every socket-listen
// when there is more than one; SocketPath alone is the single one.
func socketRowsFrom(name string, state service.ServiceState, body string) []socketRow {
	var single string
	var paths []string
	for _, line := range strings.Split(body, "\n") {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "SocketPath":
			single = v
		case "SocketPaths":
			// One word per listener; a netlink one is shown as
			// netlink:FAMILY:GROUP (service.ShowListen).
			for _, w := range strings.Fields(v) {
				paths = append(paths, service.ListenFromShow(w))
			}
		}
	}
	if len(paths) == 0 && single != "" {
		paths = []string{single}
	}
	rows := make([]socketRow, 0, len(paths))
	for _, p := range paths {
		rows = append(rows, socketRow{listen: p, kind: socketKind(p), name: name, state: strings.ToLower(state.String())})
	}
	return rows
}

// socketKind names a listener's family as openOneSocket reads it.
func socketKind(listen string) string {
	switch {
	case strings.HasPrefix(listen, "tcp"):
		return "Stream (TCP)"
	case strings.HasPrefix(listen, "udp"):
		return "Datagram (UDP)"
	case strings.HasPrefix(listen, "unixgram:"):
		return "Datagram (Unix)"
	case strings.HasPrefix(listen, "unixpacket:"):
		return "SequentialPacket (Unix)"
	case strings.HasPrefix(listen, "fifo:"):
		return "FIFO"
	case strings.HasPrefix(listen, "netlink:"):
		return "Netlink"
	case strings.HasPrefix(listen, "special:"), strings.HasPrefix(listen, "special-rw:"):
		return "Special"
	default:
		return "Stream (Unix)"
	}
}

func printSockets(w io.Writer, rows []socketRow) {
	if len(rows) == 0 {
		fmt.Fprintln(w, "No loaded service has a socket-listen.")
		return
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].listen < rows[j].listen })
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "LISTEN\tTYPE\tSERVICE\tSTATE")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.listen, r.kind, r.name, r.state)
	}
	tw.Flush()
	fmt.Fprintf(w, "\n%d socket(s) listed.\n", len(rows))
}
