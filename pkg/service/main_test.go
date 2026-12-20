//go:build linux

package service

import (
	"net"
	"os"
	"os/signal"
	"testing"

	"golang.org/x/sys/unix"
)

// TestMain turns off core dumps for the test process and everything it
// forks.
//
// Several tests drive the watchdog and timeout-abort paths, which send
// SIGABRT to the child on purpose — systemd parity, so the child leaves
// a core for diagnosis. With the common core_pattern of "core" and no
// core limit, that child dumps into the test's working directory, which
// is the package directory: `go test ./...` left a pkg/service/core
// behind, half a megabyte of a `sleep` process's memory sitting in the
// source tree.
//
// The limit is inherited across fork and exec, so setting it once here
// covers every process a test starts. It changes nothing about how
// slinit behaves in production, where the abort is what an operator
// wants a core from.
func TestMain(m *testing.M) {
	_ = unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: 0, Max: 0})
	slinitSignals()
	if os.Getenv(acceptOneEnv) != "" {
		os.Exit(acceptOneHelper())
	}
	os.Exit(m.Run())
}

// slinitSignals gives what the tests start the signal dispositions slinit
// gives its services, whatever this process was started with. A shell script
// runs `go test ... &` with SIGINT and SIGQUIT ignored, and nohup adds SIGHUP.
// Ignored signals stay ignored across fork and exec, and a shell cannot even
// trap them, so that a SIGINT, which ends an interruptible start or one that
// timed out, did nothing: 15 tests failed, each time, waiting for the stop.
// One that is caught is back at its default in a child. slinit claims all of
// these at its start (pkg/eventloop), and so has no such difference.
func slinitSignals() {
	for _, sig := range []os.Signal{unix.SIGHUP, unix.SIGINT, unix.SIGQUIT, unix.SIGTERM} {
		if signal.Ignored(sig) {
			signal.Notify(make(chan os.Signal, 1), sig) // discards it, as before
		}
	}
}

// acceptOneEnv turns the test binary into a socket-activated server for
// tests that need a real child: it accepts one connection on the
// inherited LISTEN_FDS socket (fd 3), writes "hello\n" and exits.
const acceptOneEnv = "SLINIT_TEST_ACCEPT_ONE"

func acceptOneHelper() int {
	ln, err := net.FileListener(os.NewFile(3, "listen-fd"))
	if err != nil {
		return 2
	}
	conn, err := ln.Accept()
	if err != nil {
		return 3
	}
	conn.Write([]byte("hello\n"))
	conn.Close()
	return 0
}
