//go:build race

package unixsock

import "syscall"

// received tells the race detector that what the sender did before it wrote
// happened before now. A read(2) made with package syscall does; recvmsg does
// not. This one is for no bytes, and takes nothing from the socket.
func received(fd int) { _, _ = syscall.Read(fd, nil) }
