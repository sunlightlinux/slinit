// slinit-detect-virt — systemd-detect-virt(1) for slinit.
//
// Prints the virtualization the system runs in, by systemd's ids
// ("kvm", "qemu", "docker", "systemd-nspawn", ...), or "none" and exit
// status 1 on bare metal. Scripts and packages call systemd-detect-virt
// to choose a code path; this answers them on a system without systemd.
//
// The detection is pkg/service's, the code behind condition-
// virtualization, so a script and a service condition never disagree.
//
//	slinit-detect-virt            container first, then VM
//	slinit-detect-virt --vm       the hypervisor, even from a container
//	slinit-detect-virt -cq        exit status only
//	slinit-detect-virt --chroot   exit 0 in a chroot
//	slinit-detect-virt --cvm      the confidential VM (sev, tdx, ...)
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/service"
)

var version = "dev"

// Seams for the tests: the real probes answer for the machine the test
// runs on.
var (
	detectAny       = service.DetectVirtualization
	detectContainer = service.DetectContainer
	detectVM        = service.DetectVM
	inUserns        = service.RunningInUserns
	inChroot        = runningInChroot
	detectCVM       = service.DetectConfidentialVirtualization
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type mode int

const (
	modeAny mode = iota
	modeContainer
	modeVM
	modeChroot
	modePrivateUsers
	modeCVM
)

// run parses args as systemd-detect-virt does and returns the exit
// status: 0 when the thing asked about is detected, 1 when it is not or
// on an error.
func run(args []string, stdout, stderr io.Writer) int {
	m, quiet := modeAny, false
	for _, a := range args {
		switch a {
		case "--version":
			fmt.Fprintf(stdout, "slinit-detect-virt %s\n", version)
			return 0
		case "-h", "--help":
			usage(stdout)
			return 0
		case "--container":
			m = modeContainer
		case "--vm":
			m = modeVM
		case "--chroot":
			m = modeChroot
		case "--private-users":
			m = modePrivateUsers
		case "--list":
			// Printed as soon as it is read, as systemd's
			// DUMP_STRING_TABLE returns from option parsing.
			vms, containers := service.VirtualizationIDs()
			fmt.Fprintln(stdout, "none")
			for _, s := range append(vms, containers...) {
				fmt.Fprintln(stdout, s)
			}
			return 0
		case "--cvm":
			m = modeCVM
		case "--list-cvm":
			for _, s := range service.ConfidentialVirtualizationIDs() {
				fmt.Fprintln(stdout, s)
			}
			return 0
		case "--quiet":
			quiet = true
		default:
			// Short options, alone or bundled as getopt takes them (-cq).
			if len(a) < 2 || a[0] != '-' || a[1] == '-' {
				fmt.Fprintf(stderr, "slinit-detect-virt: unexpected argument %q\n", a)
				return 1
			}
			for _, c := range a[1:] {
				switch c {
				case 'c':
					m = modeContainer
				case 'v':
					m = modeVM
				case 'r':
					m = modeChroot
				case 'q':
					quiet = true
				case 'h':
					usage(stdout)
					return 0
				default:
					fmt.Fprintf(stderr, "slinit-detect-virt: unknown option -%c\n", c)
					usage(stderr)
					return 1
				}
			}
		}
	}

	var id string
	switch m {
	case modeCVM:
		id := detectCVM()
		if !quiet {
			fmt.Fprintln(stdout, id)
		}
		return status(id != "none")
	case modeChroot:
		yes, err := inChroot()
		if err != nil {
			fmt.Fprintf(stderr, "slinit-detect-virt: cannot tell whether this is a chroot: %v\n", err)
			return 1
		}
		return status(yes)
	case modePrivateUsers:
		return status(inUserns())
	case modeContainer:
		id = detectContainer()
	case modeVM:
		id = detectVM()
	default:
		id = detectAny()
	}
	if id == "" {
		id = "none"
	}
	if !quiet {
		fmt.Fprintln(stdout, id)
	}
	return status(id != "none")
}

func status(yes bool) int {
	if yes {
		return 0
	}
	return 1
}

// runningInChroot is systemd's running_in_chroot: the root directory is
// not PID 1's. $SYSTEMD_IGNORE_CHROOT, as systemd honours it, says no.
func runningInChroot() (bool, error) {
	if v := strings.ToLower(os.Getenv("SYSTEMD_IGNORE_CHROOT")); v == "1" || v == "yes" || v == "true" || v == "on" {
		return false, nil
	}
	var pid1, self syscall.Stat_t
	if err := syscall.Stat("/proc/1/root", &pid1); err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return false, errors.New("/proc is not mounted")
		}
		return false, fmt.Errorf("/proc/1/root: %w", err)
	}
	if err := syscall.Stat("/", &self); err != nil {
		return false, err
	}
	return pid1.Dev != self.Dev || pid1.Ino != self.Ino, nil
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: slinit-detect-virt [OPTIONS]

Detect execution in a virtualized environment, as systemd-detect-virt.

  -c --container       Only detect whether this is a container
  -v --vm              Only detect whether this is a VM
  -r --chroot          Detect whether this is a chroot (exit status only)
     --private-users   Detect whether this is a user namespace (exit status only)
  -q --quiet           Do not print the id
     --list            List the ids that can be printed
     --cvm             Only detect whether this is a confidential VM
     --list-cvm        List the confidential VM ids that can be printed
  -h --help            Show this help
     --version         Show the version
`)
}
