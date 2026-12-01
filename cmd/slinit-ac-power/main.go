// slinit-ac-power reports whether the machine runs on external power, as
// systemd-ac-power(1) does, for scripts (a cron job that should not run
// on battery, a backup that waits for the charger): exit status 0 on AC,
// 1 on battery; with --low, 0 when off AC with the battery at or below 5%.
// The answer is pkg/power's, the one condition-ac-power and slinit-logind
// give. Installed as systemd-ac-power too.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/sunlightlinux/slinit/pkg/getopt"
	"github.com/sunlightlinux/slinit/pkg/power"
)

var version = "dev"

const usage = `%s [OPTIONS...]

Report whether we are connected to an external power source.

  -h --help      Show this help
     --version   Show package version
  -v --verbose   Show state as text
     --low       Check if battery is discharging and low
`

// sysRoot is prepended to /sys; "" in use, a tree in the tests.
var sysRoot = ""

func run(args []string, stdout, stderr io.Writer) int {
	prog := "slinit-ac-power"
	verbose, low := false, false
	given, rest, perr := getopt.Parse(prog, args, []getopt.Option{
		{Long: "help", Short: 'h'},
		{Long: "version"},
		{Long: "verbose", Short: 'v'},
		{Long: "low"},
	})
	for _, f := range given {
		switch f.Name {
		case "help":
			fmt.Fprintf(stdout, usage, prog)
			return 0
		case "version":
			fmt.Fprintf(stdout, "slinit-ac-power %s\n", version)
			return 0
		case "verbose":
			verbose = true
		case "low":
			low = true
		}
	}
	if perr != nil {
		fmt.Fprintln(stderr, perr)
		return 1
	}
	if len(rest) > 0 {
		fmt.Fprintln(stderr, "This program takes no arguments.")
		return 1
	}
	var yes bool
	if low {
		yes = power.DischargingAndLow(sysRoot)
	} else {
		yes = power.OnAC(sysRoot)
	}
	if verbose {
		if yes {
			fmt.Fprintln(stdout, "yes")
		} else {
			fmt.Fprintln(stdout, "no")
		}
	}
	if yes {
		return 0
	}
	return 1
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Printf("slinit-ac-power %s\n", version)
		return
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
