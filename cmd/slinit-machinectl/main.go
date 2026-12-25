// slinit-machinectl — inspect + tweak slinit's flat-file container
// registry (/run/slinit/machines/). Modelled on systemd machinectl's
// most useful subset for slinit's simpler runtime model:
//
//	register <name> <pid> [--class=…] [--service=…] [--root=…]
//	    Write a registry entry. Overwrites atomically.
//	unregister <name>
//	    Delete a registry entry.
//	list
//	    Table of every registered machine + Alive status.
//	status <name>
//	    Verbose dump of one machine's registry fields + liveness.
//	show <name>
//	    Raw contents of the registry file (for scripting/debug).
//
// No D-Bus, no machined daemon. slinit-nspawn (Tier 3) and any
// operator scripts write registry entries directly via pkg/machine;
// this CLI is just a convenient facade over the same package.
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"text/tabwriter"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/machine"
)

const usage = `Usage: slinit-machinectl <command> [args…]

Commands:
  register <name> <pid> [--class=CLASS] [--service=SVC] [--root=PATH]
                                 Register a container in /run/slinit/machines/
  unregister <name>              Remove a machine's registry entry
  list                           List every registered machine + liveness
  status <name>                  Show one machine's fields + liveness
  show <name>                    Print the raw registry file for scripting

Env:
  SLINIT_MACHINES_DIR            Override the registry directory (test/rootless)

Registry format is a plain file per machine — inspect with cat(1),
scripts can write directly if they prefer not to use this tool.
`

// version is set at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

var stdout util.Stdout

func main() {
	// --version, alone: checked before anything else runs, so no other
	// argument changes meaning. The value is stamped by the package
	// build (-X main.version=...).
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Fprintf(&stdout, "slinit-machinectl version %s\n", version)
		stdout.Exit("slinit-machinectl", 0)
	}
	if dir := os.Getenv("SLINIT_MACHINES_DIR"); dir != "" {
		machine.SetDir(dir)
	}
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "-h", "--help", "help":
		fmt.Fprint(&stdout, usage)
	case "register":
		err = doRegister(args)
	case "unregister":
		err = doUnregister(args)
	case "list":
		err = doList(args)
	case "status":
		err = doStatus(args)
	case "show":
		err = doShow(args)
	default:
		fmt.Fprintf(os.Stderr, "slinit-machinectl: unknown command %q (try -h)\n", cmd)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-machinectl: %v\n", err)
		os.Exit(1)
	}
	stdout.Exit("slinit-machinectl", 0)
}

func doRegister(args []string) error {
	fs := flag.NewFlagSet("register", flag.ContinueOnError)
	var class, service, root string
	fs.StringVar(&class, "class", "", "informational class tag (container/vm/namespace/chroot)")
	fs.StringVar(&service, "service", "", "slinit service that owns this container")
	fs.StringVar(&root, "root", "", "container rootfs as visible from the host (else /proc/PID/root)")
	// Options before or after <name> <pid>, as the usage shows them: the
	// flag package alone stops at the first argument that is not one.
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(pos) != 2 {
		return fmt.Errorf("register: want <name> <pid>, got %d args", len(pos))
	}
	name := pos[0]
	pid, err := strconv.Atoi(pos[1])
	if err != nil {
		return fmt.Errorf("register: pid %q: %w", pos[1], err)
	}
	return machine.Register(machine.Machine{
		Name: name, PID: pid, Class: class, Service: service, Root: root,
	})
}

func doUnregister(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("unregister: want <name>, got %d args", len(args))
	}
	return machine.Unregister(args[0])
}

func doList(args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("list: takes no arguments")
	}
	machines, err := machine.List()
	if err != nil {
		return err
	}
	if len(machines) == 0 {
		fmt.Fprintln(&stdout, "(no machines registered)")
		return nil
	}
	w := tabwriter.NewWriter(&stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tPID\tALIVE\tCLASS\tSERVICE\tROOT")
	for _, m := range machines {
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t%s\n",
			m.Name, m.PID, m.State(), dashIfEmpty(m.Class),
			dashIfEmpty(m.Service), dashIfEmpty(m.Root))
	}
	return w.Flush()
}

func doStatus(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("status: want <name>, got %d args", len(args))
	}
	m, err := machine.Lookup(args[0])
	if err != nil {
		return err
	}
	if m == nil {
		return fmt.Errorf("status: no such machine %q under %s", args[0], machine.Dir())
	}
	fmt.Fprintf(&stdout, "Name:    %s\n", m.Name)
	fmt.Fprintf(&stdout, "PID:     %d\n", m.PID)
	state := m.State()
	fmt.Fprintf(&stdout, "Alive:   %v\n", state.Usable())
	fmt.Fprintf(&stdout, "State:   %s\n", stateWords(state, m))
	fmt.Fprintf(&stdout, "Class:   %s\n", dashIfEmpty(m.Class))
	fmt.Fprintf(&stdout, "Service: %s\n", dashIfEmpty(m.Service))
	fmt.Fprintf(&stdout, "Root:    %s\n", dashIfEmpty(m.Root))
	if m.Root == "" {
		fmt.Fprintf(&stdout, "         (resolves to /proc/%d/root)\n", m.PID)
	}
	return nil
}

func doShow(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("show: want <name>, got %d args", len(args))
	}
	m, err := machine.Lookup(args[0])
	if err != nil {
		return err
	}
	if m == nil {
		return fmt.Errorf("show: no such machine %q", args[0])
	}
	fmt.Fprintf(&stdout, "%d\n", m.PID)
	if m.Class != "" {
		fmt.Fprintf(&stdout, "CLASS=%s\n", m.Class)
	}
	if m.Service != "" {
		fmt.Fprintf(&stdout, "SERVICE=%s\n", m.Service)
	}
	if m.Root != "" {
		fmt.Fprintf(&stdout, "ROOT=%s\n", m.Root)
	}
	if !m.Legacy() {
		fmt.Fprintf(&stdout, "STARTTIME=%d\n", m.StartTime)
	}
	return nil
}

// stateWords explains a State for `status`.
func stateWords(s machine.State, m *machine.Machine) string {
	switch s {
	case machine.StateAlive:
		return "running"
	case machine.StateLegacy:
		return "running, as far as can be told: registered by an older slinit, " +
			"which recorded no start time to tell it from a reused PID (restart the container to re-register it)"
	case machine.StateReused:
		return fmt.Sprintf("stale: PID %d now belongs to another process", m.PID)
	case machine.StateUnknown:
		if m.StartTime == 0 {
			return fmt.Sprintf("PID %d exists but its identity cannot be checked (no start time was recorded at registration)", m.PID)
		}
		return fmt.Sprintf("PID %d exists but its identity cannot be checked (/proc hidden?)", m.PID)
	}
	return "stale: not running"
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
