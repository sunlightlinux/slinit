package service

import "github.com/sunlightlinux/slinit/pkg/process"

// SocketOptions are the per-listener options of a service's
// socket-listen sockets: the native forms of systemd [Socket] settings.
// The zero value changes nothing, so a service that uses none of them
// opens and passes its sockets exactly as before.
type SocketOptions struct {
	// FDNames names the listeners in LISTEN_FDNAMES (socket-fdname):
	// one name for all of them, or one per socket-listen, in order.
	FDNames []string
}

// SetSocketOptions sets the per-listener socket options.
func (sr *ServiceRecord) SetSocketOptions(o SocketOptions) { sr.socketOpts = o }

// SocketOptions returns the per-listener socket options.
func (sr *ServiceRecord) SocketOptions() SocketOptions { return sr.socketOpts }

// applySocketParams hands the options the child's start needs to the
// exec parameters.
func (o *SocketOptions) applySocketParams(params *process.ExecParams) {
	params.SocketFDNames = o.FDNames
}
