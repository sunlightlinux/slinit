package service

import (
	"syscall"

	"github.com/sunlightlinux/slinit/internal/ipcclean"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// removeIPCMax is how many entries of /dev/shm, and of /dev/mqueue, the
// remove-ipc of one service looks at. The users of the machine choose how
// many there are, and every other service waits meanwhile.
const removeIPCMax = 100000

// removeIPC is remove-ipc at the end of a service; a variable so that no
// test removes what the machine's own users have.
var removeIPC = ipcclean.RemoveUID

// hostUIDOf is the UID on the host of a service that runs as uid, which in
// a namespace-user is the namespace's and on the host somebody else's. 0,
// whose objects are left alone, for a service with no user of its own.
func hostUIDOf(uid uint32, cloneflags uintptr, maps []syscall.SysProcIDMap) uint32 {
	if uid == 0 {
		return 0
	}
	host, _ := process.HostUID(cloneflags, maps, uid)
	return host
}
