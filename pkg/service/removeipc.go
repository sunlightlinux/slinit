package service

import "github.com/sunlightlinux/slinit/internal/ipcclean"

// removeIPCMax is how many entries of /dev/shm, and of /dev/mqueue, the
// remove-ipc of one service looks at. The users of the machine choose how
// many there are, and every other service waits meanwhile.
const removeIPCMax = 100000

// removeIPC is remove-ipc at the end of a service; a variable so that no
// test removes what the machine's own users have.
var removeIPC = ipcclean.RemoveUID
