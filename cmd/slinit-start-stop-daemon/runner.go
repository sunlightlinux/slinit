package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// runnerWrapArgs prepends slinit-runner to the exec plan when any
// child-side hardening flag is set. Returns (execPath, argv, true,
// nil) when a wrap was applied, or ("", nil, false, nil) when no wrap
// is needed and the caller should exec `binary` with `argv` directly.
//
// When both --startas and --exec are set, the caller's argv[0] carries
// the desired argv[0] override (Debian convention). We forward it via
// slinit-runner's --argv0 flag so the runner re-exec's `binary` while
// presenting argv[0]=<opts.Exec> to the child.
func runnerWrapArgs(opts Options, binary string, argv []string) (string, []string, bool, error) {
	if opts.Capabilities == "" && opts.Securebits == "" && !opts.NoNewPrivs {
		return "", nil, false, nil
	}
	runner, err := locateRunner()
	if err != nil {
		return "", nil, false, err
	}
	runnerArgs := []string{"slinit-runner"} // argv[0] presented to runner
	if opts.NoNewPrivs {
		runnerArgs = append(runnerArgs, "--no-new-privs")
	}
	if opts.Capabilities != "" {
		ambient, bounding, err := process.ParseDaemonCapabilities(opts.Capabilities)
		if err != nil {
			return "", nil, false, fmt.Errorf("--capabilities: %w", err)
		}
		for _, c := range ambient {
			runnerArgs = append(runnerArgs, "--ambient-cap="+strconv.FormatUint(uint64(c), 10))
		}
		for _, c := range bounding {
			runnerArgs = append(runnerArgs, "--bounding-cap="+strconv.FormatUint(uint64(c), 10))
		}
	}
	if opts.Securebits != "" {
		bits, err := process.ParseSecurebits(opts.Securebits)
		if err != nil {
			return "", nil, false, fmt.Errorf("--secbits: %w", err)
		}
		runnerArgs = append(runnerArgs, "--securebits="+strconv.FormatUint(uint64(bits), 10))
	}
	// --argv0 preserves Debian's --startas/--exec split: `binary` is
	// what the kernel exec's, argv[0] presented to the child is
	// argv[0] the caller already computed (opts.Exec when different
	// from binary). Only emit when they actually differ, so the plain
	// hardening-only case stays as-is.
	if len(argv) > 0 && argv[0] != binary {
		runnerArgs = append(runnerArgs, "--argv0="+argv[0])
	}
	// Positional tail: real binary + user args. The runner exec's
	// args[0] (binary) with argv = [--argv0 or args[0], args[1:]...].
	runnerArgs = append(runnerArgs, "--", binary)
	runnerArgs = append(runnerArgs, argv[1:]...)
	return runner, runnerArgs, true, nil
}

func locateRunner() (string, error) {
	if p, err := exec.LookPath("slinit-runner"); err == nil {
		return p, nil
	}
	self, err := os.Executable()
	if err == nil {
		sibling := filepath.Join(filepath.Dir(self), "slinit-runner")
		if _, err := os.Stat(sibling); err == nil {
			return sibling, nil
		}
	}
	return "", fmt.Errorf("slinit-runner not found on PATH; --capabilities/--secbits/--no-new-privs need it")
}
