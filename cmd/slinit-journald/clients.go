package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sunlightlinux/slinit/pkg/journald"
)

// systemdClients are the sockets of -native-socket and -stdout-socket.
type systemdClients struct {
	*journald.Clients
	native *journald.Receiver
	stdout *journald.StreamServer
}

// serveSystemdClients opens the sockets asked for ("" = not). One that
// cannot be opened, most of all because systemd-journald serves it, is
// reported and left out: slinit's own log is worth more than these.
func serveSystemdClients(ctx context.Context, native, stdout string, sink journald.Sink) *systemdClients {
	c := &systemdClients{Clients: journald.NewClients(sink)}
	report := func(flag, path string, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit-journald: WARN -%s is off: %v\n", flag, err)
			return
		}
		fmt.Fprintf(os.Stderr, "slinit-journald: serving systemd's journal clients on %s\n", path)
	}
	if native != "" {
		r, err := journald.NewNativeReceiver(native, c.Clients)
		if report("native-socket", native, err); err == nil {
			c.native = r
			r.Run(ctx)
		}
	}
	if stdout != "" {
		s, err := journald.NewStreamServer(stdout, c.Clients)
		if report("stdout-socket", stdout, err); err == nil {
			c.stdout = s
			s.Run()
		}
	}
	return c
}

// stop closes the sockets and waits until what came is stored.
func (c *systemdClients) stop() {
	report := func(err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "slinit-journald: %v\n", err)
		}
	}
	if c.native != nil {
		report(c.native.Stop())
	}
	if c.stdout != nil {
		report(c.stdout.Stop())
	}
}
